package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/metadata"
)

// rawCodec 透传手写 protobuf 字节，不需要 protoc 生成代码。
type rawCodec struct{}

func (rawCodec) Name() string { return "proto" }
func (rawCodec) Marshal(v any) ([]byte, error) {
	switch t := v.(type) {
	case *[]byte:
		return *t, nil
	case []byte:
		return t, nil
	}
	return nil, fmt.Errorf("rawCodec: unsupported type")
}
func (rawCodec) Unmarshal(data []byte, v any) error {
	p, ok := v.(*[]byte)
	if !ok {
		return fmt.Errorf("rawCodec: unsupported type")
	}
	*p = data
	return nil
}

func init() { encoding.RegisterCodec(rawCodec{}) }

func pbVarint(n uint64) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if n == 0 {
			return out
		}
	}
}

func pbEncStr(field int, s string) []byte {
	b := []byte(s)
	out := []byte{byte(field<<3 | 2)}
	out = append(out, pbVarint(uint64(len(b)))...)
	return append(out, b...)
}

func pbDecode(buf []byte) map[int]any {
	out := map[int]any{}
	i := 0
	for i < len(buf) {
		key := buf[i]
		i++
		f := int(key >> 3)
		wt := key & 7
		switch wt {
		case 0:
			var v uint64
			var sh uint
			for {
				if i >= len(buf) {
					return out
				}
				b := buf[i]
				i++
				v |= uint64(b&0x7f) << sh
				sh += 7
				if b&0x80 == 0 {
					break
				}
			}
			if f == 1 {
				out[f] = v != 0
			} else {
				out[f] = v
			}
		case 2:
			var ln uint64
			var sh uint
			for {
				if i >= len(buf) {
					return out
				}
				b := buf[i]
				i++
				ln |= uint64(b&0x7f) << sh
				sh += 7
				if b&0x80 == 0 {
					break
				}
			}
			if i+int(ln) > len(buf) {
				return out
			}
			s := string(buf[i : i+int(ln)])
			i += int(ln)
			arr, _ := out[f].([]string)
			out[f] = append(arr, s)
		default:
			return out
		}
	}
	return out
}

func pbFirstStr(d map[int]any, f int) string {
	if arr, ok := d[f].([]string); ok && len(arr) > 0 {
		return arr[0]
	}
	return ""
}

type Cd2Client struct {
	Addr    string
	Token   string
	Timeout time.Duration
	mu      sync.Mutex
	conn    *grpc.ClientConn
}

func NewCd2Client() *Cd2Client {
	addr := os.Getenv("CD2_ADDR")
	if addr == "" {
		addr = "127.0.0.1:19798"
	}
	addr = strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(addr, "http://"), "https://"), "/"), "/")
	return &Cd2Client{Addr: addr, Token: os.Getenv("CD2_TOKEN"), Timeout: 20 * time.Second}
}

func (c *Cd2Client) Ready() bool { return c.Token != "" }

func (c *Cd2Client) channel() (*grpc.ClientConn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		return c.conn, nil
	}
	conn, err := grpc.NewClient(c.Addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodec(rawCodec{})),
	)
	if err != nil {
		return nil, err
	}
	c.conn = conn
	return c.conn, nil
}

func (c *Cd2Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
}

// Delete 批量删除；路径用容器内视角（如 /115open/...）。返回 (ok, detail)。
func (c *Cd2Client) Delete(paths []string) (bool, string) {
	clean := make([]string, 0, len(paths))
	for _, p := range paths {
		if p != "" {
			clean = append(clean, p)
		}
	}
	if len(clean) == 0 {
		return false, "no paths"
	}
	if !c.Ready() {
		return false, "cd2 backend 未就绪（缺 CD2_TOKEN）"
	}
	conn, err := c.channel()
	if err != nil {
		return false, fmt.Sprint(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.Token)
	var req []byte
	method := "/clouddrive.CloudDriveFileSrv/DeleteFile"
	if len(clean) == 1 {
		req = pbEncStr(1, clean[0])
	} else {
		method = "/clouddrive.CloudDriveFileSrv/DeleteFiles"
		for _, p := range clean {
			req = append(req, pbEncStr(1, p)...)
		}
	}
	var resp []byte
	if err := conn.Invoke(ctx, method, &req, &resp); err != nil {
		return false, truncate(err.Error(), 160)
	}
	d := pbDecode(resp)
	ok, _ := d[1].(bool)
	if ok {
		return true, "ok"
	}
	return ok, pbFirstStr(d, 2)
}

func (c *Cd2Client) Stat() (bool, string) {
	conn, err := c.channel()
	if err != nil {
		return false, fmt.Sprint(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var req []byte
	var resp []byte
	if err := conn.Invoke(ctx, "/clouddrive.CloudDriveFileSrv/GetSystemInfo", &req, &resp); err != nil {
		return false, truncate(err.Error(), 120)
	}
	d := pbDecode(resp)
	return true, fmt.Sprintf("version_field3=%v user=%s", d[3], pbFirstStr(d, 2))
}

var _ = binary.LittleEndian
