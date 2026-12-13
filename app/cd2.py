"""CloudDrive2 gRPC 删除后端。

接口（clouddrive.proto 1.2.0，实测 1.1.3 可用）：
  service CloudDriveFileSrv { rpc DeleteFile(FileRequest) returns (FileOperationResult) }
  FileRequest { string path = 1; optional bool forceRefresh = 2; }
  FileOperationResult { bool success = 1; string errorMessage = 2; repeated string resultFilePaths = 3; }
认证：metadata 里 `authorization: Bearer <token>`；token 可用 GetToken(账号密码) 或面板创建的 API Token。
"""
import logging
import os

log = logging.getLogger("cd2")

try:
    import grpc
except ImportError:      # 未安装 grpcio 时后端不可用，调用方回退到挂载删除
    grpc = None


def _varint(n):
    out = b""
    while True:
        b = n & 0x7F
        n >>= 7
        out += bytes([b | (0x80 if n else 0)])
        if not n:
            return out


def _enc_str(field, s):
    b = s.encode()
    return bytes([(field << 3) | 2]) + _varint(len(b)) + b


def _decode(buf):
    i, out = 0, {}
    while i < len(buf):
        key = buf[i]
        i += 1
        f, wt = key >> 3, key & 7
        if wt == 0:
            v, sh = 0, 0
            while True:
                b = buf[i]
                i += 1
                v |= (b & 0x7F) << sh
                sh += 7
                if not (b & 0x80):
                    break
            out[f] = bool(v) if f == 1 else v
        elif wt == 2:
            ln, sh = 0, 0
            while True:
                b = buf[i]
                i += 1
                ln |= (b & 0x7F) << sh
                sh += 7
                if not (b & 0x80):
                    break
            out.setdefault(f, []).append(buf[i:i + ln].decode("utf-8", "replace"))
            i += ln
        else:
            break
    return out


class Cd2Client:
    def __init__(self, addr=None, token=None, timeout=20):
        self.addr = (addr or os.environ.get("CD2_ADDR") or "127.0.0.1:19798").replace(
            "http://", "").replace("https://", "").rstrip("/")
        self.token = token or os.environ.get("CD2_TOKEN") or ""
        self.timeout = timeout
        self._ch = None

    @property
    def ready(self):
        return bool(grpc and self.token)

    def _channel(self):
        # channel 复用：每次新建且不关闭会持续占用连接
        if self._ch is None:
            self._ch = grpc.insecure_channel(self.addr)
        return self._ch

    def close(self):
        if self._ch is not None:
            try:
                self._ch.close()
            finally:
                self._ch = None

    def delete(self, paths):
        """批量删除；返回 (ok, detail)。路径用容器内视角（如 /115open/...）。"""
        paths = [p for p in (paths or []) if p]
        if not paths:
            return False, "no paths"
        if not self.ready:
            return False, "cd2 backend 未就绪（缺 grpcio 或 CD2_TOKEN）"
        md = [("authorization", "Bearer " + self.token)]
        try:
            ch = self._channel()
            if len(paths) == 1:
                req = _enc_str(1, paths[0])
                r = ch.unary_unary("/clouddrive.CloudDriveFileSrv/DeleteFile")(
                    req, timeout=self.timeout, metadata=md)
                d = _decode(r)
                ok = bool(d.get(1))
                return ok, (d.get(2) or [""])[0] if not ok else "ok"
            buf = b""
            for p in paths:
                buf += _enc_str(1, p)
            r = ch.unary_unary("/clouddrive.CloudDriveFileSrv/DeleteFiles")(
                buf, timeout=self.timeout, metadata=md)
            d = _decode(r)
            ok = bool(d.get(1))
            return ok, (d.get(2) or [""])[0] if not ok else "ok"
        except grpc.RpcError as e:
            return False, "%s: %s" % (e.code(), str(e.details())[:160])
        except Exception as e:
            return False, repr(e)

    def stat(self):
        """连通性自检（免认证 GetSystemInfo）。"""
        if not grpc:
            return False, "grpcio 未安装"
        try:
            ch = self._channel()
            r = ch.unary_unary("/clouddrive.CloudDriveFileSrv/GetSystemInfo")(b"", timeout=8)
            d = _decode(r)
            return True, "version_field3=%s user=%s" % (d.get(3), (d.get(2) or [""])[0])
        except grpc.RpcError as e:
            return False, "%s: %s" % (e.code(), str(e.details())[:120])
