"""极简状态页 + 手动触发接口（stdlib）。"""
import datetime
import hmac
import ipaddress
import json
import logging
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlparse, parse_qs

log = logging.getLogger("web")

# 剧迷完结频道近 300 条实测出现过的分类；用于页面首次勾选时给全清单（消息数为 0 也列出）
KNOWN_CATEGORIES = [
    "国产剧", "欧美剧", "日剧", "韩剧", "泰印剧", "日漫", "国漫", "纪录片",
    "综艺", "国产短剧", "儿童",
    "外语电影", "华语电影", "日韩泰电影", "动画电影", "特摄电影", "未分类",
]

PAGE = r"""<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>TG 完结收尾</title>
<link rel="icon" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'%3E%3Cdefs%3E%3ClinearGradient id='g' x1='0' y1='0' x2='1' y2='1'%3E%3Cstop offset='0' stop-color='%234f8cff'/%3E%3Cstop offset='1' stop-color='%237c5cff'/%3E%3C/linearGradient%3E%3C/defs%3E%3Crect width='64' height='64' rx='15' fill='url(%23g)'/%3E%3Cpath d='M25 19.5l17 12.5-17 12.5z' fill='%23ffffff'/%3E%3Cpath d='M17 46.5l5 5 10-10' stroke='%23ffffff' stroke-width='4.5' fill='none' stroke-linecap='round' stroke-linejoin='round' opacity='.92'/%3E%3C/svg%3E">
<style>
:root{
  --bg:#0a0c11;--side:#0d1017;--card:#12151d;--card2:#161a24;--fg:#e8eaf0;--muted:#8a93a6;
  --line:#1f2430;--line2:#2a3040;--acc:#4f8cff;--acc2:#2f6bd8;
  --ok:#3fb950;--warn:#d29922;--bad:#f85149;--r:11px;
}
@media(prefers-color-scheme:light){:root{
  color-scheme:light;
  --bg:#f6f7f9;--side:#ffffff;--card:#ffffff;--card2:#fafbfc;--fg:#14171f;--muted:#6b7385;
  --line:#e6e8ee;--line2:#d8dbe4;--acc:#2563eb;--acc2:#1d4ed8;
  --ok:#0f8a3c;--warn:#a16207;--bad:#d1242f;
}}
*{box-sizing:border-box}
html,body{margin:0;height:100%;background:var(--bg);color:var(--fg)}
body{font:14px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Hiragino Sans GB","Microsoft YaHei",sans-serif;-webkit-font-smoothing:antialiased}
.app{display:flex;min-height:100vh}

/* 侧边栏 */
.side{width:216px;flex:0 0 216px;background:var(--side);border-right:1px solid var(--line);
  display:flex;flex-direction:column;position:sticky;top:0;height:100vh}
.brand{display:flex;align-items:center;gap:10px;padding:18px 16px 14px}
.brand .mark{width:30px;height:30px;border-radius:9px;background:linear-gradient(135deg,var(--acc),#7c5cff);
  display:grid;place-items:center;font-size:15px;flex:0 0 auto}
.brand .t{font-size:14px;font-weight:650;letter-spacing:.01em;line-height:1.25}
.brand .s{font-size:11px;color:var(--muted)}
nav{padding:6px 8px;display:flex;flex-direction:column;gap:2px;flex:1}
nav a{display:flex;align-items:center;gap:9px;padding:9px 10px;border-radius:8px;color:var(--muted);
  font-size:13px;text-decoration:none;cursor:pointer;position:relative;transition:.13s}
nav a:hover{background:color-mix(in srgb,var(--fg) 5%,transparent);color:var(--fg)}
nav a.on{background:color-mix(in srgb,var(--acc) 13%,transparent);color:var(--fg);font-weight:550}
nav a.on::before{content:"";position:absolute;left:0;top:9px;bottom:9px;width:2px;border-radius:2px;background:var(--acc)}
nav a .n{margin-left:auto;font-size:11px;color:var(--muted);font-variant-numeric:tabular-nums}
.side-foot{padding:12px 16px 16px;border-top:1px solid var(--line);font-size:11.5px;color:var(--muted)}
.side-foot .row{display:flex;align-items:center;gap:7px}
.dot{width:7px;height:7px;border-radius:50%;background:var(--ok);box-shadow:0 0 0 3px color-mix(in srgb,var(--ok) 18%,transparent)}

/* 内容 */
main{flex:1;min-width:0;padding:24px 26px 60px}
.page{display:none}
.page.on{display:block}
.head{display:flex;align-items:baseline;gap:10px;margin-bottom:16px;flex-wrap:wrap}
.filters{display:flex;align-items:center;gap:6px;margin-left:auto;flex-wrap:wrap}
.chip{border:1px solid var(--line2);background:var(--card2);color:var(--fg2);
  border-radius:7px;padding:3px 10px;font-size:12px;line-height:1.6;cursor:pointer;
  font-family:inherit;transition:background .12s,border-color .12s,color .12s}
.chip:hover{border-color:color-mix(in srgb,var(--fg) 22%,transparent);color:var(--fg)}
.chip.on{background:color-mix(in srgb,var(--acc) 14%,transparent);
  border-color:color-mix(in srgb,var(--acc) 42%,transparent);color:var(--acc);font-weight:500}
.chip.datein{padding:2px 6px;color:var(--muted)}
.chip.datein.on{color:var(--acc)}
.head h1{font-size:16px;font-weight:650;margin:0;letter-spacing:.01em}
.head .sub{font-size:12px;color:var(--muted)}

/* KPI */
.grid{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:10px;margin-bottom:16px}
@media(max-width:620px){.grid{grid-template-columns:repeat(2,minmax(0,1fr))}}
.kpi{background:var(--card);border:1px solid var(--line);border-radius:var(--r);padding:14px 15px;position:relative;overflow:hidden}
.kpi::after{content:"";position:absolute;left:0;top:0;bottom:0;width:2px;background:var(--acc);opacity:.5}
.kpi b{display:block;font-size:24px;font-weight:650;letter-spacing:-.02em;line-height:1.2;font-variant-numeric:tabular-nums}
.kpi span{color:var(--muted);font-size:11.5px}

/* 卡片 */
.card{background:var(--card);border:1px solid var(--line);border-radius:var(--r);margin-bottom:14px;overflow:hidden}
.card>div.bar,.card>#cats,.card>#recs,.card>#items,.card>#msgs,.card>#acts,.card>#acts-mini{overflow-x:auto}
table{min-width:660px}
.card>h2{display:flex;align-items:center;gap:8px;font-size:12px;font-weight:600;letter-spacing:.07em;
  color:var(--muted);margin:0;padding:13px 16px 11px}
.card>h2::before{content:"";width:3px;height:12px;border-radius:2px;background:var(--acc);opacity:.85}
.card>h2 .hint{letter-spacing:0;font-weight:400;color:var(--muted);font-size:11.5px}
.bar{display:flex;gap:9px;align-items:center;flex-wrap:wrap;padding:0 16px 12px}
.bar .sub{margin:0}

/* 表 */
table{width:100%;border-collapse:separate;border-spacing:0;font-size:12.5px}
th{text-align:left;font-weight:500;font-size:11px;letter-spacing:.05em;color:var(--muted);
  padding:9px 14px;border-top:1px solid var(--line);border-bottom:1px solid var(--line);
  background:var(--card2);white-space:nowrap}
td{padding:10px 14px;border-bottom:1px solid var(--line);vertical-align:middle}
tr:last-child td{border-bottom:none}
tbody tr:hover td{background:color-mix(in srgb,var(--fg) 3%,transparent)}
td.mono,th.mono{font-family:ui-monospace,SFMono-Regular,"JetBrains Mono",Consolas,monospace;font-size:11.5px;color:var(--muted)}
.nowrap{white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:260px}
/* 分类/时间这类短字段不要换行，标题列允许换行 */
#recs td:nth-child(1),#recs td:nth-child(2),#msgs td:nth-child(1),#msgs td:nth-child(2),
#items td:nth-child(3),#acts td:nth-child(1),#acts td:nth-child(2){
  white-space:nowrap}
/* ---------- 完结判定表：宽屏表格 / 窄屏卡片 ---------- */
#items table{table-layout:fixed;width:100%;max-width:1240px;min-width:1166px}
#items th,#items td{padding:0 8px;height:44px;vertical-align:middle;white-space:nowrap}
#items th+th,#items td+td{border-left:1px solid color-mix(in srgb,var(--fg) 7%,transparent)}
#items th{font-size:11.5px;letter-spacing:.03em}
#items td{color:var(--fg2);font-size:13px}
#items td.mono{font-size:12.5px}
#items .fx{font-size:11.5px}
#items td.c-ttl{overflow:hidden;color:var(--fg)}
#items .specwrap{overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-size:11.5px}
/* 列宽：标题定宽，剩余宽度全部给「规格」（原来给标题，短标题时右边留一大片空白，
   而规格反而被截断）。其余列压到内容所需最小宽度。 */
/* 列宽用固定值、表格不铺满：每列只比内容宽一点，多余空白留在表格右边缘，
   不会夹在「标题」和「年份」之间（百分比方案会把空白按比例放大到标题列）。 */
#items .c-ttl{width:auto;min-width:240px}
#items .c-time{width:90px}
#items .c-year{width:56px}
#items .c-tmdb{width:54px}
#items .c-ep{width:92px}
#items .c-spec{width:196px}
#items .c-files{width:42px}
#items .c-size{width:62px}
#items .c-cat{width:52px}
#items .c-store{width:84px}
#items .c-share{width:98px}
#items .c-state{width:100px}
#items .specwrap{font-size:12.5px}
#items .c-state .mini{margin-left:6px;padding:0 6px;height:20px;line-height:18px;font-size:11px}
#items .tline{display:flex;align-items:baseline;gap:8px;min-width:0}
#items .tline b{flex:0 1 auto;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-weight:520}
#items .tline .tid{flex:0 0 auto}

/* 窄屏（内嵌面板、手机）：一行折叠成一张卡，不再横向滚动 */
@media (max-width:1430px){
  #items table{display:block;min-width:0;width:100%;table-layout:auto}
  #items thead{display:none}
  #items tbody{display:block}
  #items tr{display:grid;grid-template-columns:repeat(auto-fit,minmax(132px,1fr));
    gap:5px 12px;padding:11px 13px;border-bottom:1px solid var(--line);height:auto}
  #items tbody tr:hover td{background:none}
  #items td,#items .c-ttl,#items .c-time,#items .c-year,#items .c-tmdb,#items .c-ep,
  #items .c-spec,#items .c-files,#items .c-size,#items .c-cat,#items .c-store,
  #items .c-share,#items .c-state{width:auto}
  #items td{display:flex;align-items:center;gap:6px;padding:0;height:auto;border:none;
    white-space:nowrap;overflow:hidden;text-overflow:ellipsis;font-size:12.5px}
  #items td.mono{font-size:12px}
  #items td::before{content:attr(data-k);color:var(--muted);font-size:10.5px;flex:0 0 auto;opacity:.8}
  #items td.c-ttl{grid-column:1/-1;width:auto;order:-1;margin-bottom:4px;font-size:14px}
  #items td.c-ttl::before{display:none}
  #items td.c-spec{grid-column:span 2}
  #items .fx{padding:1px 6px 1px 5px;font-size:10.5px;gap:4px}
  #items .fxbox{gap:6px}
  
  #items .fxbox{min-width:0}
}
td b{font-weight:600}
.tid{color:var(--muted);font-size:11px;font-family:ui-monospace,Consolas,monospace}
.fxbox{display:flex;gap:5px;flex-wrap:nowrap;min-width:96px;align-items:center}
.fx{display:inline-flex;align-items:center;gap:5px;padding:1px 8px 1px 7px;border-radius:999px;
  font-size:11px;line-height:1.75;white-space:nowrap;border:1px solid var(--line2);
  color:var(--muted);background:var(--card2)}
.fx::before{content:"";width:5px;height:5px;border-radius:50%;background:currentColor;flex:0 0 5px}
.fx.y{color:var(--ok);border-color:color-mix(in srgb,var(--ok) 38%,transparent);
  background:color-mix(in srgb,var(--ok) 9%,transparent);font-weight:500}
.fx.y::before{background:var(--ok);box-shadow:0 0 0 2px color-mix(in srgb,var(--ok) 22%,transparent)}
.fx.n::before{background:transparent;box-shadow:inset 0 0 0 1px currentColor;opacity:.55}
.fx.w{color:var(--warn);border-color:color-mix(in srgb,var(--warn) 38%,transparent);
  background:color-mix(in srgb,var(--warn) 10%,transparent)}
.fx.w::before{background:var(--warn)}
.fx.b{color:var(--bad);border-color:color-mix(in srgb,var(--bad) 38%,transparent);
  background:color-mix(in srgb,var(--bad) 10%,transparent)}
.fx.b::before{background:var(--bad)}
a.fx{text-decoration:none}

/* 标签 */
.tag{display:inline-flex;align-items:center;gap:6px;padding:2px 9px 2px 8px;border-radius:999px;
  font-size:11px;line-height:1.7;border:1px solid var(--line2);color:var(--muted);white-space:nowrap}
.tag::before{content:"";width:5px;height:5px;border-radius:50%;background:currentColor;opacity:.9}
.t-ok{color:var(--ok);border-color:color-mix(in srgb,var(--ok) 35%,transparent);background:color-mix(in srgb,var(--ok) 9%,transparent)}
.t-warn{color:var(--warn);border-color:color-mix(in srgb,var(--warn) 35%,transparent);background:color-mix(in srgb,var(--warn) 9%,transparent)}
.t-bad{color:var(--bad);border-color:color-mix(in srgb,var(--bad) 35%,transparent);background:color-mix(in srgb,var(--bad) 9%,transparent)}

/* 控件 */
button{font:inherit;font-size:12.5px;background:var(--acc);color:#fff;border:0;border-radius:8px;
  padding:7px 14px;cursor:pointer;transition:.15s}
button:hover{background:var(--acc2)}
button.ghost{background:transparent;color:var(--fg);border:1px solid var(--line2)}
button.ghost:hover{border-color:var(--acc);color:var(--acc);background:color-mix(in srgb,var(--acc) 8%,transparent)}
button.mini{padding:4px 10px;font-size:11.5px;border-radius:7px}
input[type=date]{background:var(--card2);color:var(--fg);border:1px solid var(--line2);border-radius:8px;
  padding:6px 9px;font:inherit;font-size:12.5px}
input[type=checkbox]{width:15px;height:15px;accent-color:var(--acc);cursor:pointer}
input[type=checkbox]:disabled{cursor:not-allowed;opacity:.35}
label.chk{display:inline-flex;align-items:center;gap:7px;font-size:12px;color:var(--muted);cursor:pointer;user-select:none}
tr.off td{opacity:.45}
tr.off:hover td{opacity:.75}
.empty{color:var(--muted);padding:24px 16px;font-size:12.5px;text-align:center}
.mono{font-family:ui-monospace,SFMono-Regular,Consolas,monospace;font-size:11.5px}
a.mono{color:var(--acc);text-decoration:none}
a.mono:hover{text-decoration:underline}

@media(max-width:760px){
  .app{flex-direction:column}
  .side{width:auto;flex:none;height:auto;position:static;border-right:0;border-bottom:1px solid var(--line)}
  nav{flex-direction:row;overflow-x:auto;gap:4px;padding:4px 10px 10px}
  nav a{white-space:nowrap;padding:7px 11px}
  nav a.on::before{display:none}
  nav a .n{display:none}
  .side-foot{display:none}
  .brand{padding:14px 16px 8px}
  main{padding:16px 14px 48px}
  th,td{padding:8px 10px}
}
</style></head><body>
<div class="app">
  <aside class="side">
    <div class="brand">
      <div class="mark">🎬</div>
      <div><div class="t">TG 完结收尾</div><div class="s">剧迷115 · 完结频道</div></div>
    </div>
    <nav id="nav">
      <a onclick="go('overview')" data-p="overview">概览</a>
      <a onclick="go('cats')" data-p="cats">分类与映射 <span class="n" id="n-cats"></span></a>
      <a onclick="go('records')" data-p="records">转存记录</a>
      <a onclick="go('items')" data-p="items">完结判定 <span class="n" id="n-items"></span></a>
      <a onclick="go('msgs')" data-p="msgs">消息</a>
      <a onclick="go('acts')" data-p="acts">动作日志</a>
    </nav>
    <div class="side-foot">
      <div class="row"><span class="dot"></span><span id="svc">在线</span></div>
      <div style="margin-top:5px">更新 <span id="sub">—</span></div>
    </div>
  </aside>

  <main>
    <section class="page on" id="page-overview">
      <div class="head"><h1>概览</h1><span class="sub">今天的处理情况</span></div>
      <div class="grid" id="kpi"></div>
      <div class="card"><h2>最近动作</h2><div id="acts-mini"></div></div>
    </section>

    <section class="page" id="page-cats">
      <div class="head"><h1>分类与映射</h1><span class="sub">勾选＝监控并处理；未勾选只入库、不判定、不领取</span></div>
      <div class="card">
        <div class="bar">
          <button onclick="saveCats()">保存分类</button>
          <label class="chk"><input type="checkbox" id="hideunmapped" onchange="toggleHide()"> 隐藏未配置映射的分类</label>
          <span id="catsave" class="sub"></span>
        </div>
        <div id="cats"><div class="empty">加载中…</div></div>
      </div>
    </section>

    <section class="page" id="page-records">
      <div class="head"><h1>转存记录</h1><span class="sub">按天查询当天完成的转存再分享</span></div>
      <div class="card">
        <div class="bar">
          <input type="date" id="daypick" onchange="loadRecords()">
          <button class="ghost mini" onclick="loadRecords(true)">刷新</button>
          <span id="recsum" class="sub"></span>
        </div>
        <div id="recs"></div>
      </div>
    </section>

    <section class="page" id="page-items">
      <div class="head"><h1>完结判定</h1><span class="sub">已判定完结的条目与可执行动作</span>
        <div class="filters" id="item-filter">
          <button class="chip on" data-days="0">全部</button>
          <button class="chip" data-days="3">最近三天</button>
          <button class="chip" data-days="7">最近一周</button>
          <input type="date" id="item-date" class="chip datein" title="按日期筛选">
        </div>
      </div>
      <div class="card"><div id="items"></div></div>
    </section>

    <section class="page" id="page-msgs">
      <div class="head"><h1>消息</h1><span class="sub">频道最近抓取</span></div>
      <div class="card"><div id="msgs"></div></div>
    </section>

    <section class="page" id="page-acts">
      <div class="head"><h1>动作日志</h1><span class="sub">判定 / 转存 / 清理的完整记录</span></div>
      <div class="card"><div id="acts"></div></div>
    </section>
  </main>
</div>

<script>
const CN={watching:'追更中',finished:'已完结',archived:'已转存',cleaned:'已清理',skipped:'已跳过',
  tmdb_status_ended:'TMDB 已完结',episodes_complete:'集数已齐',tmdb_not_ended:'TMDB 仍在更新',
  tmdb_missing:'TMDB 查询失败',not_finished:'未完结',missing_link:'无领取链接',
  no_share_folder:'未配置分享目录',no_target:'无归档目标',incomplete:'本地集数不全',
  message_ended:'TG 标完结',message_complete:'TG 标完结',auto_failed:'清理失败',no_source:'本地无源可删',
  link_error:'换取链接异常',not_archived:'未转存不清理',out_of_prefix:'路径不在白名单',not_media_dir:'目录名不合规',
  pending_archive:'推送/归档未完成',recent_change:'源目录近期有变动'};
const cn=s=>{
  if(!s) return '';
  const t=String(s);
  if(CN[t]) return CN[t];
  if(t.startsWith('auto_failed')) return '清理失败';
  if(t.startsWith('failed:')) return '删除失败';
  if(t.startsWith('rejected:')) return '已拒绝';
  return t;
};
const esc=s=>String(s??'').replace(/[&<>"]/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;"}[c]));
const stateCls=s=>(s==='finished'||s==='archived'||s==='cleaned')?'t-ok':(s==='watching'?'t-warn':'t-bad');
const TOKEN=new URLSearchParams(location.search).get('token')||'';
const RES={ok:'成功',True:'成功',finished:'已完结',not_finished:'未完结',planned:'已计划',
  dry_run:'演练',deleted:'已删除',skipped:'已跳过',removed:'已移除',no_source:'无源可删',
  link_error:'换取链接异常',no_share_folder:'未配分享目录',missing_link:'无领取链接',
  no_target:'无归档目标',no_share_folder:'未配分享目录'};
const resultCn=r=>{const t=String(r??'');return RES[t]||t;};
/* 状态列用的短文案：正常完结叫「已完结」，其余给最短的异常词 */
const SHORT={incomplete:'集数不全',no_source:'无源',tmdb_missing:'TMDB 失败',
  tmdb_not_ended:'TMDB 更新中',not_finished:'未完结',tmdb_status_ended:'已完结',
  episodes_complete:'已完结',link_error:'取链失败',no_share_folder:'未配目录',
  missing_link:'无领取链接',no_target:'无归档目标',out_of_prefix:'路径越界',
  not_archived:'未转存',auto_failed:'清理失败'};
const shortNote=n=>SHORT[String(n??'')]||cn(n);
/* 动作类型中文化 */
const KIND={reshare:'转存再分享',transfer:'转存',transfer_plan:'转存计划',judge:'完结判定',
  judge_skip:'判定跳过',cleanup:'清理源文件',library_scan:'库扫描',category_skip:'分类跳过',
  genre_skip:'类型跳过',category_filter:'分类设置',archive_plan:'归档计划',rollback:'数据回滚',
  auto_cleanup:'自动清理',rescrape:'重新刮削'};
const kindCn=k=>KIND[String(k??'')]||String(k??'');
/* 详情里的判定原因中文化，并去掉后面的证据字典 */
const detailCn=v=>{
  let t=String(v??'');
  t=t.split(' | {')[0];
  const M=[['message_ended','TG 标完结'],['message_complete','TG 标完结'],
    ['tmdb_status_ended','TMDB 已完结'],['episodes_complete','集数已齐'],
    ['tmdb_not_ended','TMDB 仍在更新'],['tmdb_missing','TMDB 查询失败'],
    ['not_finished','未完结'],['no_share_folder','未配置分享目录'],
    ['missing_link','无领取链接'],['no_target','无归档目标'],['incomplete','本地集数不全']];
  for(const [k,v2] of M){ if(t.startsWith(k)){ t=v2+t.slice(k.length); break; } }
  return t;
};
function localTime(iso){
  if(!iso) return '';
  const d=new Date(iso);
  if(isNaN(d)) return String(iso).slice(5,16).replace('T',' ');
  const p=n=>String(n).padStart(2,'0');
  return p(d.getMonth()+1)+'-'+p(d.getDate())+' '+p(d.getHours())+':'+p(d.getMinutes());
}
async function j(u,o){o=o||{};if(TOKEN){u+=(u.indexOf('?')>=0?'&':'?')+'token='+encodeURIComponent(TOKEN);}
  const r=await fetch(u,o);
  if(!r.ok){const t=await r.text();throw new Error('HTTP '+r.status+' '+t.slice(0,120));}
  return r.json();}

const loaded={};
function go(p){
  document.querySelectorAll('.page').forEach(e=>e.classList.remove('on'));
  document.querySelectorAll('#nav a').forEach(e=>e.classList.remove('on'));
  const pg=document.getElementById('page-'+p); if(pg)pg.classList.add('on');
  const nv=document.querySelector('#nav a[data-p="'+p+'"]'); if(nv)nv.classList.add('on');
  location.hash=p;
  if(p==='cats') loadCats();
  else if(p==='records') loadRecords();
  else if(p==='items') loadItems();
  else if(p==='msgs') loadMsgs();
  else if(p==='acts') loadActs();
  else loadOverview();
}
function initial(){
  const h=(location.hash||'#overview').slice(1);
  go(['overview','cats','records','items','msgs','acts'].indexOf(h)>=0?h:'overview');
}

let CAT=null;
async function loadCats(){
  CAT=await j('/api/categories');
  const hu=document.getElementById('hideunmapped');
  if(hu) hu.checked = localStorage.getItem('hideUnmapped')==='1';
  const hide=localStorage.getItem('hideUnmapped')==='1';
  const rows=(CAT.items||[]).filter(r=>!hide||!!r.share_path);
  document.getElementById('n-cats').textContent=(CAT.items||[]).filter(r=>r.inc).length;
  if(!rows.length){document.getElementById('cats').innerHTML='<div class="empty">没有可显示的分类</div>';return;}
  document.getElementById('cats').innerHTML='<table><thead><tr>'
    +'<th>分类</th><th>消息</th><th>监控</th><th>STRM 生成目录</th><th>本地归档</th></tr></thead><tbody>'
    +rows.map(r=>{
      const i=(CAT.items||[]).indexOf(r);
      const sp=r.share_path?esc(r.share_path.replace('/movie_strm/share_strm/','')):'<span class="tag t-bad">未配置</span>';
      const ld=r.local_dir?esc('Emby/'+r.local_dir):'<span class="tag t-bad">未配置</span>';
      return '<tr class="'+(r.inc?'':'off')+'"><td><b>'+esc(r.name)+'</b></td>'
        +'<td class="mono">'+r.count+'</td>'
        +'<td><input type="checkbox" '+(r.inc?'checked':'')+' '+(r.share_path?'':'disabled title="先在配置里补映射"')
        +' onchange="setCat('+i+',this.checked)"></td>'
        +'<td class="mono nowrap" title="'+esc(r.share_path||'')+'">'+sp+'</td>'
        +'<td class="mono nowrap" title="'+esc(r.local_dir?'Emby/'+r.local_dir:'')+'">'+ld+'</td></tr>';
    }).join('')+'</tbody></table>';
}
function toggleHide(){
  const el=document.getElementById('hideunmapped');
  localStorage.setItem('hideUnmapped', el.checked?'1':'0');
  loadCats();
}
function setCat(i,on){const r=CAT.items[i]; if(!r)return; r.inc=on; r.exc=false; loadCats();}
async function saveCats(){
  const inc=CAT.items.filter(r=>r.inc).map(r=>r.name);
  const d=await j('/api/categories',{method:'POST',headers:{'Content-Type':'application/json'},
    body:JSON.stringify({include:inc,exclude:[]})});
  document.getElementById('catsave').textContent=d.ok?('已保存：监控 '+inc.length+' 个分类，立即生效'):'保存失败';
}

async function doClean(tmdb){
  const p=await j('/api/cleanup/plan?tmdb='+tmdb);
  const acc=p.accepted||[];
  if(!acc.length){alert('没有可清理目录：'+((p.rejected||[]).map(x=>cn(x.reason)).join('；')||'未知'));return;}
  const list=acc.map(x=>'• '+x.path+'  '+x.size+(x.strm_size?('  +strm '+x.strm_size):'')).join('；');
  if(!confirm('将删除以下网盘源目录（不可恢复）：'+list+'。确认删除？'))return;
  const r=await j('/api/cleanup/execute?tmdb='+tmdb,{method:'POST'});
  const MAP={deleted:'已删除',dry_run:'演练未删除',disabled:'清理未启用'};
  alert((r.results||[]).map(x=>(MAP[String(x.result).split(':')[0]]||x.result)+'  '+x.path).join('；')||'无结果');
  loadItems(); loadOverview();
}

async function loadRecords(force){
  const el=document.getElementById('daypick');
  if(force||!el.value){const d=new Date();el.value=d.getFullYear()+'-'+String(d.getMonth()+1).padStart(2,'0')+'-'+String(d.getDate()).padStart(2,'0');}
  const d=await j('/api/records?date='+el.value);
  const rows=d.records||[];
  document.getElementById('recsum').textContent=rows.length?('当天 '+rows.length+' 条'):'当天无记录';
  document.getElementById('recs').innerHTML=rows.length
    ?'<table><thead><tr><th>时间</th><th>分类</th><th>标题</th><th>落点目录</th><th>结果</th></tr></thead><tbody>'
      +rows.map(r=>'<tr><td class="mono">'+esc((r.ts||'').slice(11,19))+'</td>'
        +'<td>'+esc(r.category||'')+'</td>'
        +'<td><b>'+esc(r.title||'')+'</b> <span class="tid">'+esc(r.year||'')+'</span></td>'
        +'<td class="mono nowrap" title="'+esc(r.target||'')+'">'+esc((r.target||'').replace('/movie_strm/share_strm/',''))+'</td>'
        +'<td><span class="tag '+(r.result==='True'||r.result==='ok'?'t-ok':'t-bad')+'">'
        +((r.result==='True'||r.result==='ok')?'成功':'失败')+'</span></td></tr>').join('')
      +'</tbody></table>'
    :'<div class="empty">当天没有转存/再分享记录</div>';
}

let itemDays = 0, itemDate = '';
function itemQuery(){
  if(itemDate) return '?date='+encodeURIComponent(itemDate);
  if(itemDays) return '?days='+itemDays;
  return '';
}
async function loadItems(){
  const it=(await j('/api/items'+itemQuery())).items||[];
  document.getElementById('n-items').textContent=it.filter(x=>x.state==='finished'||x.state==='archived').length;
  document.getElementById('items').innerHTML=it.length
    ?'<table><thead><tr><th class="c-time">时间</th><th class="c-ttl">标题</th><th class="c-year">年份</th><th class="c-tmdb">TMDB</th><th class="c-ep">季集</th><th class="c-spec">规格</th><th class="c-files">文件</th><th class="c-size">大小</th><th class="c-cat">分类</th><th class="c-store">网盘源文件</th><th class="c-share">分享</th><th class="c-state">状态</th></tr></thead><tbody>'
      +it.map(r=>{
        const canClean = !r.purged && r.has_source
          && (r.state==='archived'||r.state==='finished');
        const act = canClean
          ? '<button class="ghost mini" title="清理网盘源文件" onclick="doClean('+r.tmdb_id+')">清理</button>'
          : '';
        const dot=(on,txt,tip)=>{
          return '<span class="fx '+(on?'y':'n')+'"'+(tip?' title="'+esc(tip)+'"':'')+'>'+esc(txt)+'</span>';
        };
        const purgeTxt = r.purged ? dot(true,'已清除')
          : (r.no_source ? dot(false,'无源文件','网盘上没有对应实体目录')
                         : dot(false,'未清除','源文件仍在网盘上'));
        // 只保留「网盘清理」这一个维度：转存与分享是同一次动作的结果，列出来冗余
        const prog = r.purged
          ? '<span class="fx y" title="判定：'+esc(cn(r.note))+'">已清除</span>'
          : purgeTxt;
        // 11 列：季+集合并、本地副本+网盘源文件合并
        const td=(k,cls,html)=>'<td class="'+cls+'" data-k="'+k+'">'+html+'</td>';
        const epTxt=(r.m_season||'')+(r.m_epts||'')||'—';
        // 分享：115 会因违规取消分享，所以除了「有没有链接」还要看后台校验结果
        // 分享列 = 转存再分享这件事的状态：动作是否成功 → 生成的链接是否还有效
        // 分享列只保留三个值：长期 / 违规 / —，统一套胶囊框（与其它列一致）
        const shareTxt = (r.has_share && r.share_ok && !r.share_vio)
          ? '<span class="fx y" title="分享有效，到期：'+esc(r.share_expire||'未知')+'">'
            +esc(r.share_expire||'长期')+'</span>'
          : (r.has_share && r.share_vio
              ? '<span class="fx b" title="115 标记该分享含违规文件">违规</span>'
              : '<span class="fx n" title="'+esc(
                    r.share_gone ? ('分享已失效：'+(r.share_err||'已取消'))
                    : (r.share_failed ? ('转存再分享失败：'+(r.rs_detail||'')) : '没有分享链接'))+'">—</span>');
        // 状态列：正常完结只显示「已完结」，异常才显示具体原因（悬停看原值）
        const n=String(r.note||'');
        const okNote=!n||/^(message_ended|message_complete|tmdb_status_ended|episodes_complete|no_source)$/.test(n);
        const stateTxt = r.state==='watching'
          ? dot(false,'追更中')
          : (okNote ? '<span class="fx y">已完结</span>'
                    : '<span class="fx w" title="'+esc(cn(n))+'">'+esc(shortNote(n))+'</span>');
        return '<tr>'
          +td('时间','c-time mono',esc(localTime(r.m_time)))
          +'<td class="c-ttl"><div class="tline"><b title="'+esc(r.title||'')+'">'+esc(r.title||'')+'</b></div></td>'
          +td('年份','c-year mono',esc(r.year||'—'))
          +td('TMDB','c-tmdb mono',esc(r.tmdb_id||'—'))
          +td('季集','c-ep mono',esc(epTxt))
          +td('规格','c-spec','<div class="specwrap" title="'+esc(r.m_spec||'')+'">'
               +esc(r.m_spec||'—')+'</div>')
          +td('文件','c-files mono',esc(r.m_files||'—'))
          +td('大小','c-size mono',esc(r.m_size||'—'))
          +td('分类','c-cat',esc(r.category||'—'))
          +td('网盘','c-store','<div class="fxbox">'+prog+'</div>')
          +td('分享','c-share',shareTxt)
          +td('状态','c-state',stateTxt+act)+'</tr>';
      }).join('')+'</tbody></table>'
    :'<div class="empty">暂无条目</div>';
}

document.addEventListener('DOMContentLoaded',()=>{
  const box=document.getElementById('item-filter');
  const din=document.getElementById('item-date');
  if(!box||!din) return;
  box.querySelectorAll('button.chip').forEach(b=>{
    b.onclick=()=>{
      itemDays=parseInt(b.dataset.days||'0',10)||0;
      itemDate='';
      din.value='';
      din.classList.remove('on');
      box.querySelectorAll('button.chip').forEach(x=>x.classList.toggle('on',x===b));
      loadItems();
    };
  });
  din.onchange=()=>{
    itemDate=din.value||'';
    if(itemDate){
      itemDays=0;
      box.querySelectorAll('button.chip').forEach(x=>x.classList.remove('on'));
      din.classList.add('on');
    }else{
      const first=box.querySelector('button.chip[data-days="0"]');
      if(first){first.classList.add('on');}
    }
    loadItems();
  };
});

async function loadMsgs(){
  const ms=(await j('/api/messages')).messages||[];
  document.getElementById('msgs').innerHTML=ms.length
    ?'<table><thead><tr><th>时间</th><th>分类</th><th>标题</th><th>状态</th><th>链接</th></tr></thead><tbody>'
      +ms.slice(0,40).map(r=>'<tr><td class="mono">'+esc(localTime(r.msg_date))+'</td>'
        +'<td>'+esc(r.category||'')+'</td>'
        +'<td><b>'+esc(r.title||'')+'</b> <span class="tid">'+esc(r.year||'')+'</span></td>'
        +'<td><span class="tag '+(/完结/.test(r.state||'')?'t-ok':'')+'">'+esc(r.state||'—')+'</span></td>'
        +'<td>'+(r.link?'<a class="mono" href="'+esc(r.link)+'" target="_blank" rel="noreferrer">分享</a>':'<span class="sub">—</span>')+'</td></tr>').join('')
      +'</tbody></table>'
    :'<div class="empty">暂无消息</div>';
}

function actsTable(list){
  return list.length
    ?'<table><thead><tr><th>时间</th><th>类型</th><th>tmdb</th><th>结果</th><th>详情</th></tr></thead><tbody>'
      +list.map(r=>'<tr><td class="mono">'+esc((r.ts||'').slice(5,19))+'</td>'
        +'<td>'+esc(kindCn(r.kind))+'</td><td class="mono">'+esc(r.tmdb_id||'')+'</td>'
        +'<td><span class="tag '+(/^(ok|finished|dry_run|planned|True|deleted)$/.test(r.result||'')?'t-ok':'t-warn')+'">'+esc(resultCn(r.result))+'</span></td>'
        +'<td class="mono nowrap" title="'+esc(r.detail||'')+'">'+esc(detailCn(r.detail).slice(0,110))+'</td></tr>').join('')
      +'</tbody></table>'
    :'<div class="empty">暂无动作</div>';
}
async function loadActs(){
  const ac=(await j('/api/actions')).actions||[];
  document.getElementById('acts').innerHTML=actsTable(ac.slice(0,80));
}

async function loadOverview(){
  const s=await j('/api/stats');
  document.getElementById('sub').textContent=String(s.updated_at||'').slice(5,16);
  document.getElementById('kpi').innerHTML=[['消息',s.messages],['条目',s.items],['本地库',s.library],['已完结',s.finished]]
    .map(([k,v])=>'<div class="kpi"><b>'+v+'</b><span>'+k+'</span></div>').join('');
  const ac=(await j('/api/actions')).actions||[];
  const key=ac.filter(x=>!/^(library_scan|category_skip|genre_skip)$/.test(x.kind||''));
  document.getElementById('acts-mini').innerHTML=actsTable((key.length?key:ac).slice(0,8));
  loadItems();
}

initial();
setInterval(()=>{ if((location.hash||'#overview').slice(1)==='overview'||!location.hash) loadOverview(); },15000);
</script></body></html>"""


def _filter_items_by_time(items, days=0, day=""):
    """按条目的消息时间筛选。

    days=N：最近 N 个自然日（含今天），如 3 = 今天/昨天/前天
    day=YYYY-MM-DD：指定某一天（按本地时区）
    时间取的是该片最后一条频道消息的时间（与列表「时间」列一致）。
    """
    import datetime as _dt

    def _t(it):
        raw = str(it.get("m_time") or "")
        if not raw:
            return None
        try:
            t = _dt.datetime.fromisoformat(raw.replace("Z", "+00:00"))
        except ValueError:
            return None
        if t.tzinfo is None:
            t = t.replace(tzinfo=_dt.timezone.utc)
        return t

    now = _dt.datetime.now(_dt.timezone.utc)
    local_today = now.astimezone().date()
    out = []
    for it in items:
        t = _t(it)
        if t is None:
            continue
        if days:
            start_day = local_today - _dt.timedelta(days=max(0, int(days) - 1))
            start = _dt.datetime.combine(start_day, _dt.time.min).astimezone()
            if t >= start:
                out.append(it)
        elif day:
            if t.astimezone().strftime("%Y-%m-%d") == day:
                out.append(it)
    return out


class Handler(BaseHTTPRequestHandler):
    pipeline = None
    store = None
    cfg = None

    def log_message(self, *a):
        pass

    def _send(self, code, body, ctype="application/json; charset=utf-8"):
        if isinstance(body, (dict, list)):
            body = json.dumps(body, ensure_ascii=False, default=str)
        raw = body.encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    # ---------- 鉴权 ----------
    def _client_is_private(self):
        try:
            ip = ipaddress.ip_address(self.client_address[0])
            return ip.is_private or ip.is_loopback
        except Exception:
            return False

    def _authorized(self, q):
        """配置了 app.auth_token 就要求带 token；没配则只允许局域网/本机访问。

        这样默认情况下外部网络拿不到删除接口，也不需要在页面上登录。
        """
        token = (self.cfg.get("app") or {}).get("auth_token") or ""
        if not token:
            return self._client_is_private()
        given = (q.get("token") or [""])[0] or self.headers.get("X-Token") or ""
        return hmac.compare_digest(str(given), str(token))

    @staticmethod
    def _int_param(q, name, default=0):
        raw = (q.get(name) or [""])[0]
        try:
            return int(raw)
        except (TypeError, ValueError):
            return default

    def do_GET(self):
        u = urlparse(self.path)
        q = parse_qs(u.query)
        try:
            if not self._authorized(q):
                return self._send(403, {"error": "forbidden"})
            self._route_get(u, q)
        except BrokenPipeError:
            pass
        except Exception as e:
            log.exception("GET %s 处理失败: %r", u.path, e)
            try:
                self._send(500, {"error": str(e)[:200]})
            except Exception:
                pass

    def _route_get(self, u, q):
        p = u.path
        if p == "/":
            return self._send(200, PAGE, "text/html; charset=utf-8")
        if p == "/healthz":
            return self._send(200, {"ok": True})
        if p == "/api/stats":
            return self._send(200, self.store.stats())
        if p == "/api/items":
            days = self._int_param(q, "days")
            day = (q.get("date") or [""])[0].strip()
            items = self.store.list_items()
            if days or day:
                items = _filter_items_by_time(items, days, day)
            return self._send(200, {"items": items})
        if p == "/api/messages":
            return self._send(200, {"messages": self.store.list_messages()})
        if p == "/api/categories":
            counts = {r["category"]: r["count"] for r in self.store.category_stats()}
            inc = self.cfg["finish"].get("include_categories") or []
            exc = self.cfg["finish"].get("exclude_categories") or []
            for c in list(inc) + list(exc) + KNOWN_CATEGORIES:
                counts.setdefault(c, 0)
            try:
                maps = self.pipeline.category_map_info()
            except Exception:
                maps = {}
            items = []
            for k, v in sorted(counts.items(), key=lambda kv: -kv[1]):
                mp = maps.get(k) or {}
                items.append({"name": k, "count": v, "inc": k in inc, "exc": k in exc,
                              "share_dir": mp.get("share_dir", ""),
                              "share_path": mp.get("share_path", ""),
                              "local_dir": mp.get("local_dir", "")})
            return self._send(200, {"items": items, "include": inc, "exclude": exc})
        if p == "/api/records":
            day = (q.get("date") or [""])[0]
            if not day:
                day = datetime.date.today().isoformat()
            return self._send(200, {"date": day, "records": self.store.daily_records(day)})
        if p == "/api/actions":
            return self._send(200, {"actions": self.store.list_actions()})
        if p in ("/api/cleanup/plan", "/api/library"):
            ids = (q.get("tmdb") or [""])[0]
            tids = [int(x) for x in ids.split(",") if x.strip().isdigit()]
            return self._send(200, self.pipeline.cleanup_plan(tids))
        return self._send(404, {"error": "not found"})

    def do_POST(self):
        u = urlparse(self.path)
        q = parse_qs(u.query)
        try:
            if not self._authorized(q):
                return self._send(403, {"error": "forbidden"})
            self._route_post(u, q)
        except BrokenPipeError:
            pass
        except Exception as e:
            log.exception("POST %s 处理失败: %r", u.path, e)
            try:
                self._send(500, {"error": str(e)[:200]})
            except Exception:
                pass

    def _route_post(self, u, q):
        if u.path == "/api/scan":
            n = self.pipeline.rescan_library()
            return self._send(200, {"ok": True, "library": n})
        if u.path == "/api/judge":
            tid = self._int_param(q, "tmdb")
            if not tid:
                return self._send(400, {"error": "missing or invalid tmdb"})
            # 判定可能要联网换链接（最长 2 分钟），放后台跑，避免浏览器/curl 超时
            threading.Thread(target=self._judge_async, args=(tid,), daemon=True).start()
            return self._send(202, {"ok": True, "accepted": True, "tmdb": tid,
                                    "hint": "判定在后台执行，稍后刷新列表查看结果"})
        if u.path == "/api/categories":
            length = int(self.headers.get("Content-Length") or 0)
            raw = self.rfile.read(length) if length > 0 else b"{}"
            try:
                body = json.loads(raw.decode("utf-8") or "{}")
            except Exception:
                return self._send(400, {"ok": False, "error": "bad json"})
            inc = [x for x in (body.get("include") or []) if isinstance(x, str)]
            exc = [x for x in (body.get("exclude") or []) if isinstance(x, str)]
            self.cfg["finish"]["include_categories"] = inc
            self.cfg["finish"]["exclude_categories"] = exc
            self.store.set_kv("include_categories", json.dumps(inc, ensure_ascii=False))
            self.store.set_kv("exclude_categories", json.dumps(exc, ensure_ascii=False))
            self.store.log_action("category_filter", detail="收录=%s 排除=%s" % (inc, exc))
            return self._send(200, {"ok": True, "include": inc, "exclude": exc})
        if u.path == "/api/cleanup/execute":
            tid = self._int_param(q, "tmdb")
            if not tid:
                return self._send(400, {"error": "missing or invalid tmdb"})
            return self._send(200, self.pipeline.cleanup_execute([tid]))
        if u.path == "/api/cleanup/plan":
            ids = (q.get("tmdb") or [""])[0]
            tids = [int(x) for x in ids.split(",") if x.strip().isdigit()]
            return self._send(200, self.pipeline.cleanup_plan(tids))
        return self._send(404, {"error": "not found"})

    # ---------- 内部 ----------
    def _judge_async(self, tid):
        try:
            self.pipeline.judge(tid, trigger="manual")
        except Exception as e:
            log.warning("后台判定失败 tmdb=%s: %r", tid, e)

def serve(cfg, pipeline, store):
    Handler.pipeline = pipeline
    Handler.store = store
    Handler.cfg = cfg
    srv = ThreadingHTTPServer((cfg["app"]["host"], int(cfg["app"]["port"])), Handler)
    log.info("状态页: http://0.0.0.0:%s/", cfg["app"]["port"])
    t = threading.Thread(target=srv.serve_forever, daemon=True)
    t.start()
    return srv
