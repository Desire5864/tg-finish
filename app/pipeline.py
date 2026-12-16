"""编排：消息 -> 完结判定 -> 本地库比对 -> 转存/归档/清理计划。"""
import json
import logging
import os
import threading
import time

from . import library, parser

log = logging.getLogger("pipeline")


class Pipeline:
    def __init__(self, cfg, store, tmdb, adapter, cleaner, notifier=None, link_resolver=None):
        self.cfg = cfg
        self.store = store
        self.tmdb = tmdb
        self.adapter = adapter
        self.cleaner = cleaner
        self.notifier = notifier
        self.link_resolver = link_resolver
        self._lock = threading.Lock()
        # Emby 作为「本地实际有多少集」的权威来源（按 TMDB id 匹配，含文件存在性校验）
        from .emby import EmbyClient
        self.emby = EmbyClient(cfg.get("library") or {})

    # ---------- 消息入口 ----------
    def handle_message(self, rec, skip_judge=False):
        """rec: channel_id, msg_id, msg_date, text, buttons"""
        parsed = parser.parse(rec.get("text") or "")
        if not parsed:
            return None
        kind, val = parser.extract_link(rec.get("buttons"))
        link = rec.get("link")
        pw = rec.get("password")
        bot_ref = None
        if link:
            link, pw = parser.split_password(parser.normalize_link(link))
        elif kind == "url":
            link, pw = parser.split_password(parser.normalize_link(val))
        elif kind == "bot":
            # 频道可指定自己的领取机器人；未指定时沿用按钮里的 url 用户名
            bot_ref = val
        parsed.update({
            "channel_id": rec["channel_id"],
            "msg_id": rec["msg_id"],
            "msg_date": rec.get("msg_date"),
            "link": link,
            "password": pw,
            "bot_ref": bot_ref,
            "channel_bot": rec.get("bot") or "",
        })
        self.store.upsert_message(parsed)
        if not parsed.get("tmdb_id"):
            return parsed

        cat = parsed.get("category") or ""
        inc = self.cfg["finish"].get("include_categories") or []
        exc = self.cfg["finish"].get("exclude_categories") or []
        genres = parsed.get("genres") or []
        gexc = self.cfg["finish"].get("exclude_genres") or []
        bad = [g for g in genres if g in gexc]
        if bad:
            self.store.log_action("genre_skip", parsed["tmdb_id"],
                                  detail="分类=%s 类型=%s（命中黑名单 %s）" % (cat, genres, bad),
                                  result="skipped")
            parsed["skipped"] = "genre"
            return parsed
        if (inc and cat not in inc) or (cat in exc):
            self.store.log_action("category_skip", parsed["tmdb_id"],
                                  detail="分类=%s（白名单=%s 黑名单=%s）" % (cat, inc, exc),
                                  result="skipped")
            parsed["skipped"] = "category"
            return parsed

        lib = self.store.find_library(parsed["tmdb_id"])
        self.store.touch_item(parsed["tmdb_id"],
                              title=parsed["title"], year=parsed["year"],
                              category=parsed["category"],
                              local_path=(lib[0]["path"] if lib else ""))
        if not skip_judge and parsed.get("state") and "完结" in parsed["state"]:
            self.judge(parsed["tmdb_id"], trigger="message", msg=parsed)
        return parsed

    # ---------- 完结判定 ----------
    def _allowed_category(self, msg):
        """分类/类型闸。judge 必须过这道闸：
        手动触发或定时巡检不经过消息入口，否则白名单外的片也会被判定并转存。
        """
        if not msg:
            return False, "no_message"
        cat = msg.get("category") or ""
        inc = self.cfg["finish"].get("include_categories") or []
        exc = self.cfg["finish"].get("exclude_categories") or []
        gexc = self.cfg["finish"].get("exclude_genres") or []
        genres = msg.get("genres") or []
        if isinstance(genres, str):
            try:
                genres = json.loads(genres or "[]")
            except Exception:
                genres = []
        bad = [g for g in genres if g in gexc]
        if bad:
            return False, "genre:%s" % ",".join(bad)
        if inc and cat not in inc:
            return False, "category:%s" % cat
        if cat in exc:
            return False, "category_blocked:%s" % cat
        return True, "ok"

    def judge(self, tmdb_id, trigger="manual", msg=None):
        with self._lock:
            if not msg:
                row = self.store.latest_finished_message(tmdb_id)
                if row:
                    msg = {"state": row.get("state"), "episode_end": row.get("episode_end"),
                           "category": row.get("category"), "genres": row.get("genres"),
                           "link": row.get("link"), "password": row.get("password"),
                           "bot_ref": row.get("bot_ref") or None,
                           "channel_bot": row.get("channel_bot") or ""}
            ok, why = self._allowed_category(msg)
            if not ok:
                self.store.log_action("judge_skip", tmdb_id,
                                      detail="分类=%s | %s" % ((msg or {}).get("category"), why),
                                      result="skipped")
                return {"tmdb_id": tmdb_id, "finished": False, "reason": "filtered:" + why,
                        "actions": []}
            return self._judge_locked(tmdb_id, trigger, msg)

    def _judge_locked(self, tmdb_id, trigger, msg):
        cfg_f = self.cfg["finish"]
        item = self.store.get_item(tmdb_id) or {}
        lib = self.store.find_library(tmdb_id)
        local_path, local_hot, local_eps = None, 0, None
        if lib:
            top = [r for r in lib if r["is_hot"]] or lib
            local_path = top[0]["path"]
            local_hot = int(top[0]["is_hot"])
            cnt = library.count_episodes(local_path)
            local_eps = cnt["episodes"]
        # Emby 里该剧实际有多少集（含文件校验）比目录文件数准：
        # 一部剧的两季可能分散在不同 strm 目录，数单个目录会得出「集数不全」的错判
        emby = self.emby.episode_stat(tmdb_id, (item or {}).get("title") or "")
        if emby and emby.get("valid"):
            local_eps = emby["valid"]

        info = None
        try:
            info = self.tmdb.tv(tmdb_id)
        except Exception as e:
            log.warning("TMDB 查询失败 tmdb=%s: %r", tmdb_id, e)

        msg_ended = bool((msg or {}).get("state") and "完结" in str((msg or {}).get("state")))
        msg_eps = (msg or {}).get("episode_end")
        finished, reason, evidence = self.tmdb.judge_finished(
            info, local_eps, cfg_f, msg_ended=msg_ended, msg_episodes=msg_eps)
        evidence.update({"trigger": trigger, "local_path": local_path,
                         "local_hot": bool(local_hot), "local_episodes": local_eps})

        result = {
            "tmdb_id": tmdb_id,
            "title": (info or {}).get("title") or item.get("title"),
            "category": item.get("category"),
            "finished": finished,
            "reason": reason,
            "evidence": evidence,
            "actions": [],
        }
        if not finished:
            self.store.log_action("judge", tmdb_id, detail="%s | %s" % (reason, evidence),
                                  result="not_finished")
            return result

        self.store.touch_item(tmdb_id, state="finished", finished_at="now",
                              note=reason, local_path=local_path or "")
        self.store.log_action("judge", tmdb_id, detail="%s | %s" % (reason, evidence),
                              result="finished")

        # 转存再分享：无论本地有没有副本都做（本地实体与「生成可分享链接」是两件事，
        # 之前「本地有就跳过」会让已完结的片既没转存、也没归档，只剩一条计划）
        if cfg_f.get("always_reshare", True) or not local_path:
            tr = self._plan_transfer(tmdb_id, item, msg)
            result["actions"].append(tr)
            if tr.get("ok") and not tr.get("dry_run"):
                self.store.touch_item(tmdb_id, state="archived", archived_at="now")

        # 项目口径：完结 -> 转存再分享 -> 删网盘源文件。
        # 不生成归档计划：源文件随后就要删，归档（移动）没有意义。

        if self.notifier and self.cfg["notify"].get("on_finish"):
            self.notifier(self._finish_text(result))
        return result

    def _target_for(self, item):
        root = self.cfg["library"]["root"]
        return library.target_path(root, item.get("category"),
                                   self.cfg["library"].get("category_map") or {},
                                   item.get("title") or "unknown",
                                   item.get("year") or 0, item.get("tmdb_id") or 0)

    def _plan_transfer(self, tmdb_id, item, msg):
        # 定时巡检没有 msg，从库里补最近一条完结消息（含 115 链接 / bot 引用）
        if not msg:
            row = self.store.latest_finished_message(tmdb_id)
            if row:
                msg = {"link": row.get("link"), "password": row.get("password"),
                       "bot_ref": row.get("bot_ref") or None,
                       "channel_bot": row.get("channel_bot") or "",
                       "state": row.get("state"), "episode_end": row.get("episode_end")}
        link = (msg or {}).get("link")
        pw = (msg or {}).get("password")
        # 完结包常见：按钮指向配套 bot，需要用 TG 账号换链接（会消耗 bot 次数，带缓存）
        if not link and msg and msg.get("bot_ref") and self.link_resolver:
            bot_ref = msg["bot_ref"]
            forced = msg.get("channel_bot")
            if forced:
                _, _, start = bot_ref.partition("|")
                bot_ref = "%s|%s" % (forced, start)
            try:
                link, pw = self.link_resolver(bot_ref, tmdb_id, item.get("title"))
            except Exception as e:
                self.store.log_action("transfer_plan", tmdb_id, detail="换取链接异常: %r" % e,
                                      result="link_error")
                return {"kind": "transfer", "ok": False, "reason": "link_error", "detail": str(e)}
        if not msg or not link:
            self.store.log_action("transfer_plan", tmdb_id, detail="无 115 链接",
                                  result="missing_link")
            return {"kind": "transfer", "ok": False, "reason": "missing_link"}
        target = self._target_for(item)
        rel = ""
        if target:
            try:
                rel = os.path.relpath(target, self.cfg["library"]["root"]).replace("\\", "/")
            except ValueError:
                rel = ""

        strategy = (self.cfg["transfer"].get("strategy") or "reshare").lower()
        share_index, share_note = (None, "")
        if strategy == "reshare":
            try:
                share_index, share_note = self.adapter.resolve_share_index(item.get("category") or "")
            except Exception as e:
                share_index, share_note = None, "解析分享目录失败: %r" % e

        if self.cfg["transfer"].get("dry_run", True) or not self.cfg["transfer"].get("enabled", False):
            self.store.log_action("transfer_plan", tmdb_id, target=rel or (target or ""),
                                  detail="%s | strategy=%s | %s" % (link, strategy, share_note),
                                  result="dry_run")
            return {"kind": "transfer", "ok": True, "dry_run": True, "strategy": strategy,
                    "link": link, "password": pw, "target": target, "target_rel": rel,
                    "share_index": share_index, "share_note": share_note}

        if strategy == "reshare":
            if share_index is None:
                self.store.log_action("transfer", tmdb_id, detail=share_note, result="no_share_folder")
                return {"kind": "transfer", "ok": False, "reason": "no_share_folder", "detail": share_note}
            r = self.adapter.submit_share_strm(link, reshare=True, path_index=share_index)
            self.store.log_action("reshare", tmdb_id, target=share_note,
                                  detail="%s -> %s" % (link, r.code), result=str(r.ok))
            # 记下这次的分享链接，供「分享」列做有效性巡检
            if r.ok:
                self.store.set_share(tmdb_id, url=link, state=None, detail=None)
            return {"kind": "reshare", "ok": r.ok, "code": r.code, "detail": r.detail,
                    "target": target, "target_rel": rel, "share_index": share_index,
                    "share_note": share_note}

        if not rel:
            self.store.log_action("transfer", tmdb_id, detail="无法推导目标目录（分类未映射）",
                                  result="no_target")
            return {"kind": "transfer", "ok": False, "reason": "no_target"}
        r = self.adapter.transfer_share(link, pw, rel)
        self.store.log_action("transfer", tmdb_id, target=rel,
                              detail="%s -> %s" % (link, r.code), result=str(r.ok))
        return {"kind": "transfer", "ok": r.ok, "code": r.code,
                "detail": r.detail, "target": target, "target_rel": rel}

    def _finish_text(self, r):
        ev = r["evidence"]
        return ("完结：%s（tmdb-%s）\n分类：%s\n判定：%s | TMDB=%s 集数=%s 本地=%s\n本地路径：%s\n动作：%s" % (
            r["title"], r["tmdb_id"], r["category"], r["reason"], ev.get("status"),
            ev.get("tmdb_episodes"), ev.get("local_episodes"), ev.get("local_path") or "无",
            "；".join(a.get("kind", "") for a in r["actions"]) or "无"))

    def category_map_info(self):
        """分类 -> {STRM 目录名/路径, 本地归档目录}，供状态页展示映射。"""
        share_map = self.cfg["transfer"].get("share_folder_map") or {}
        local_map = self.cfg["library"].get("category_map") or {}
        out = {}
        for cat in set(list(share_map.keys()) + list(local_map.keys())):
            info = {"share_dir": share_map.get(cat) or "", "share_path": "", "local_dir": local_map.get(cat) or ""}
            if info["share_dir"]:
                try:
                    idx, note = self.adapter.resolve_share_index(cat)
                    if idx is not None:
                        folders = self.adapter.share_folders()
                        info["share_path"] = (folders[idx] or {}).get("path") or ""
                except Exception:
                    pass
            out[cat] = info
        return out

    # ---------- 本地库 ----------
    def rescan_library(self):
        root = self.cfg["library"]["root"]
        rows = library.scan(root, self.cfg["library"].get("hot_dir", "正在热更"))
        before = self.store._q("SELECT COUNT(*) FROM library_cache")[0][0]
        self.store.replace_library(rows)
        # 条目数没变就不写动作记录，避免每次重启/定时扫描把日志刷满
        if len(rows) != before:
            self.store.log_action("library_scan", detail="%d -> %d 个条目" % (before, len(rows)))
        log.info("本地库扫描完成：%d 条（上次 %d）", len(rows), before)
        return len(rows)

    # ---------- 主动完结巡检 ----------
    def check_hot_items(self, limit=50):
        """对本地热更目录里的剧主动查 TMDB，避免漏 TG 消息。"""
        items = [i for i in self.store.list_items(limit=limit)
                 if i.get("state") == "watching"]
        out = []
        for it in items:
            out.append(self.judge(it["tmdb_id"], trigger="scheduled"))
        return out

    def cleanup_execute(self, tmdb_ids):
        plan = self.cleanup_plan(tmdb_ids)
        results = self.cleaner.execute(plan["accepted"])
        for r in results:
            tid = r.get("tmdb_id")
            self.store.log_action("cleanup", tid, target=r["path"],
                                  detail="%s | %s" % (r.get("size", ""), r.get("result", "")))
            if r.get("result") == "deleted" and tid:
                self.store.touch_item(tid, state="cleaned", cleaned_at="now")
        return {"plan": plan, "results": results}

    def auto_cleanup(self):
        """自动清理：只处理「已转存且已过冷静期」的条目，默认关闭。

        缓冲期的意义：转存刚提交时 NanShare 队列可能还在跑，留几分钟再删源文件，
        避免「分享还没落定、源文件先没了」。默认 120 分钟。
        """
        ccfg = self.cfg["cleanup"]
        if not ccfg.get("auto", False):
            return []
        minutes = int(ccfg.get("auto_delay_minutes", 120))
        rows = self.store.archived_before(minutes)
        if not rows:
            return []
        out = []
        for r in rows:
            tid = r["tmdb_id"]
            try:
                res = self.cleanup_execute([tid])
                results = res.get("results") or []
                out.append({"tmdb_id": tid, "title": r.get("title"), "results": results})
                if not results:
                    rej = (res.get("plan") or {}).get("rejected") or []
                    reasons = [str(x.get("reason")) for x in rej]
                    if "pending_archive" in reasons or "recent_change" in reasons:
                        log.info("自动清理等待 tmdb=%s：%s", tid, reasons)
                        continue
                    # 区分「本地没有目录」和「有目录但集数不全」，否则页面都显示成「无源可清」
                    note = "incomplete" if "incomplete" in reasons else "no_source"
                    self.store.touch_item(tid, note=note)
                    log.info("自动清理跳过 tmdb=%s：%s %s", tid, note,
                             [x.get("local") for x in rej if x.get("reason") == "incomplete"])
                    continue
                log.info("自动清理 tmdb=%s %s", tid, r.get("title"))
                # 有目录但没删成（白名单/集数不全/删除报错）才标记失败
                if not any((x.get("result") == "deleted") for x in results):
                    self.store.touch_item(tid, note="auto_failed:" +
                                          ",".join(str(x.get("result")) for x in results)[:80])
            except Exception as e:
                log.warning("自动清理失败 tmdb=%s: %r", tid, e)
                self.store.touch_item(tid, note="auto_failed:" + str(e)[:80])
        return out

    def check_shares(self, limit=8):
        """校验到期（默认 6 小时）的分享链接，写入 ok / gone。"""
        from . import sharecheck
        rows = self.store.shares_due(hours=int(self.cfg["transfer"].get("share_check_hours", 6)),
                                     limit=limit)
        out = []
        for r in rows:
            state, detail, meta = sharecheck.check(r["share_url"])
            self.store.set_share(r["tmdb_id"], state=state, detail=detail,
                                 expire=meta.get("expire") or "", vio=meta.get("vio") or 0)
            out.append({"tmdb_id": r["tmdb_id"], "state": state, "detail": detail,
                        "expire": meta.get("expire"), "vio": meta.get("vio")})
            if state == "gone":
                log.warning("分享失效 tmdb=%s %s：%s", r["tmdb_id"], r.get("title"), detail)
            elif meta.get("vio"):
                log.warning("分享含违规文件 tmdb=%s %s（到期 %s）",
                            r["tmdb_id"], r.get("title"), meta.get("expire"))
            time.sleep(1.2)      # 别把 115 接口打太急
        if out:
            log.info("分享巡检完成：%d 条，失效 %d", len(out),
                     sum(1 for x in out if x["state"] == "gone"))
        return out

    def _pending_archive(self, tmdb_id):
        """推送/整理目录里是否还有这部剧的文件（上游还没归档完）。

        2026-12-15《此刻的生活》：22:56 删源后，00:50 Symedia 又把它从
        「归档/自动推送」搬了 4 集回「正在热更」——删源太早，和整理抢跑。
        """
        dirs = self.cfg["cleanup"].get("pending_dirs") or [
            "/CloudNAS/CloudDrive/115open/归档/自动推送",
            "/CloudNAS/CloudDrive/115open/归档/整理",
        ]
        tag = "tmdb-%s" % tmdb_id
        for root in dirs:
            try:
                if not os.path.isdir(root):
                    continue
                for name in os.listdir(root):
                    if tag in name:
                        p = os.path.join(root, name)
                        if os.path.isdir(p):
                            # 空目录不算「待处理」：《疾风劲草》删完后
                            # 归档/自动推送 里只剩空壳目录，把清理一直挡住
                            for _dp, _dn, fs in os.walk(p):
                                if fs:
                                    return name
                        else:
                            return name
            except OSError:
                continue
        return ""

    @staticmethod
    def _dir_recent(path, minutes):
        """源目录最近 N 分钟内是否还有变化（新文件/改时间）。"""
        import time as _t
        cutoff = _t.time() - int(minutes) * 60
        try:
            if os.stat(path).st_mtime > cutoff:
                return True
            for name in os.listdir(path):
                try:
                    if os.stat(os.path.join(path, name)).st_mtime > cutoff:
                        return True
                except OSError:
                    pass
        except OSError:
            return False
        return False

    def cleanup_plan(self, tmdb_ids):
        paths, skipped = [], []
        ccfg = self.cfg["cleanup"]
        require_complete = ccfg.get("require_complete", True)
        # 默认只允许删「已经转存再分享过」的条目：
        # 只判 finished 而没转存时删掉源文件，等于把片子丢了（这是数据丢失风险）。
        states = ["archived", "cleaned"]
        if not ccfg.get("require_archived", True):
            states = ["finished"] + states
        for tid in tmdb_ids:
            item = self.store.get_item(tid) or {}
            if item.get("state") not in states:
                skipped.append({"path": item.get("local_path") or "(无)", "reason": "not_archived",
                                "state": item.get("state")})
                continue
            lib = self.store.find_library(tid)
            # 保护一：推送/整理目录里还有该剧文件 → 上游没推完，先不删
            if lib and ccfg.get("wait_archive", True):
                pend = self._pending_archive(tid)
                if pend:
                    skipped.append({"path": lib[0]["path"], "reason": "pending_archive",
                                    "pending": pend})
                    continue
            # 保护二：源目录最近 N 分钟有变动 → 可能还在整理，先不删
            quiet = int(ccfg.get("quiet_minutes", 20) or 0)
            if lib and quiet and self._dir_recent(lib[0]["path"], quiet):
                skipped.append({"path": lib[0]["path"], "reason": "recent_change",
                                "minutes": quiet})
                continue
            # 已转存成功（有完整分享）时不再要求本地集数齐全：
            # 本地缺集的反而是不完整副本，留着只占空间。
            # 未转存的（finished）仍要求集数齐全，避免把不完整的当完整的删。
            archived = item.get("state") in ("archived", "cleaned")
            if require_complete and lib and not archived:
                es = self.emby.episode_stat(tid, item.get("title") or "")
                if es and es.get("valid"):
                    cnt = es["valid"]
                else:
                    cnt = library.count_episodes(lib[0]["path"])["episodes"]
                total = 0
                try:
                    total = int((self.tmdb.tv(tid) or {}).get("number_of_episodes") or 0)
                except Exception:
                    pass
                if total and cnt < total:
                    skipped.append({"path": lib[0]["path"], "reason": "incomplete",
                                    "local": cnt, "tmdb": total})
                    continue
            for r in lib:
                paths.append((r["path"], tid))
        raw = [p for p, _ in paths]
        tid_of = dict((p, t) for p, t in paths)
        accepted, rejected = self.cleaner.plan(raw)
        for item in accepted:
            item["tmdb_id"] = tid_of.get(item["path"])
        rejected.extend(skipped)
        return {"accepted": accepted, "rejected": rejected,
                "dry_run": self.cleaner.dry_run, "enabled": self.cleaner.enabled}
