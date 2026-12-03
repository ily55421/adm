package server

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"runtime"
	"sort"
)

func goos() string { return runtime.GOOS }

// randUUID 生成随机 UUID v4（与真实 server 的 ID 形态一致）。
func randUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x", uint32(nowSec()))
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// isValidUUID 校验 client_id 是否为 UUID 形态（服务端契约：非法 → 400）。
func isValidUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// orderedObject 按给定键顺序输出 JSON 对象。原版 /config 与 config.options 的
// 键顺序固定（model/providers/options/tools），差分基座逐字节比对需要它；
// 未列出的键按字典序排在其后，保证不丢字段。
type orderedObject struct {
	keys []string
	vals map[string]any
}

func newOrderedObject(keys []string, vals map[string]any) orderedObject {
	return orderedObject{keys: keys, vals: vals}
}

func (o orderedObject) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	writeKV := func(k string, v any) error {
		if !first {
			buf.WriteByte(',')
		}
		first = false
		kb, err := json.Marshal(k)
		if err != nil {
			return err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		vb, err := json.Marshal(v)
		if err != nil {
			return err
		}
		buf.Write(vb)
		return nil
	}
	written := map[string]bool{}
	for _, k := range o.keys {
		v, ok := o.vals[k]
		if !ok || written[k] {
			continue
		}
		if err := writeKV(k, v); err != nil {
			return nil, err
		}
		written[k] = true
	}
	rest := make([]string, 0, len(o.vals))
	for k := range o.vals {
		if !written[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		if err := writeKV(k, o.vals[k]); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
