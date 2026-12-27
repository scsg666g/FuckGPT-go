package platforms

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
)

// Minimal CBOR encoder/decoder sufficient for Kiro/AgentSmithy RPC payloads.
// Supports: map[string]any, []any, string, []byte, bool, nil, int/int64/float64.

func cborWriteHead(buf *bytes.Buffer, major byte, value uint64) {
	base := major << 5
	switch {
	case value < 24:
		buf.WriteByte(base | byte(value))
	case value < 256:
		buf.WriteByte(base | 24)
		buf.WriteByte(byte(value))
	case value < 65536:
		buf.WriteByte(base | 25)
		_ = binary.Write(buf, binary.BigEndian, uint16(value))
	case value < 4294967296:
		buf.WriteByte(base | 26)
		_ = binary.Write(buf, binary.BigEndian, uint32(value))
	default:
		buf.WriteByte(base | 27)
		_ = binary.Write(buf, binary.BigEndian, value)
	}
}

func cborEncodeValue(buf *bytes.Buffer, value any) error {
	switch v := value.(type) {
	case nil:
		buf.WriteByte(0xf6)
	case bool:
		if v {
			buf.WriteByte(0xf5)
		} else {
			buf.WriteByte(0xf4)
		}
	case int:
		if v >= 0 {
			cborWriteHead(buf, 0, uint64(v))
		} else {
			cborWriteHead(buf, 1, uint64(-1-v))
		}
	case int64:
		if v >= 0 {
			cborWriteHead(buf, 0, uint64(v))
		} else {
			cborWriteHead(buf, 1, uint64(-1-v))
		}
	case uint64:
		cborWriteHead(buf, 0, v)
	case float64:
		buf.WriteByte(0xfb)
		_ = binary.Write(buf, binary.BigEndian, math.Float64bits(v))
	case float32:
		buf.WriteByte(0xfa)
		_ = binary.Write(buf, binary.BigEndian, math.Float32bits(v))
	case string:
		cborWriteHead(buf, 3, uint64(len(v)))
		buf.WriteString(v)
	case []byte:
		cborWriteHead(buf, 2, uint64(len(v)))
		buf.Write(v)
	case []string:
		cborWriteHead(buf, 4, uint64(len(v)))
		for _, item := range v {
			if err := cborEncodeValue(buf, item); err != nil {
				return err
			}
		}
	case []any:
		cborWriteHead(buf, 4, uint64(len(v)))
		for _, item := range v {
			if err := cborEncodeValue(buf, item); err != nil {
				return err
			}
		}
	case []map[string]any:
		cborWriteHead(buf, 4, uint64(len(v)))
		for _, item := range v {
			if err := cborEncodeValue(buf, item); err != nil {
				return err
			}
		}
	case map[string]any:
		keys := sortedKeys(v)
		cborWriteHead(buf, 5, uint64(len(keys)))
		for _, k := range keys {
			cborWriteHead(buf, 3, uint64(len(k)))
			buf.WriteString(k)
			if err := cborEncodeValue(buf, v[k]); err != nil {
				return err
			}
		}
	case map[string]string:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		cborWriteHead(buf, 5, uint64(len(keys)))
		for _, k := range keys {
			cborWriteHead(buf, 3, uint64(len(k)))
			buf.WriteString(k)
			cborWriteHead(buf, 3, uint64(len(v[k])))
			buf.WriteString(v[k])
		}
	default:
		return fmt.Errorf("cbor: unsupported type %T", value)
	}
	return nil
}

func cborMarshal(value any) ([]byte, error) {
	var buf bytes.Buffer
	if err := cborEncodeValue(&buf, value); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func cborReadHead(data []byte, pos int) (byte, uint64, int, error) {
	if pos >= len(data) {
		return 0, 0, pos, fmt.Errorf("cbor: unexpected end")
	}
	initial := data[pos]
	pos++
	major := initial >> 5
	info := initial & 0x1f
	switch {
	case info < 24:
		return major, uint64(info), pos, nil
	case info == 24:
		if pos >= len(data) {
			return 0, 0, pos, fmt.Errorf("cbor: unexpected end")
		}
		return major, uint64(data[pos]), pos + 1, nil
	case info == 25:
		if pos+2 > len(data) {
			return 0, 0, pos, fmt.Errorf("cbor: unexpected end")
		}
		return major, uint64(binary.BigEndian.Uint16(data[pos:])), pos + 2, nil
	case info == 26:
		if pos+4 > len(data) {
			return 0, 0, pos, fmt.Errorf("cbor: unexpected end")
		}
		return major, uint64(binary.BigEndian.Uint32(data[pos:])), pos + 4, nil
	case info == 27:
		if pos+8 > len(data) {
			return 0, 0, pos, fmt.Errorf("cbor: unexpected end")
		}
		return major, binary.BigEndian.Uint64(data[pos:]), pos + 8, nil
	}
	return 0, 0, pos, fmt.Errorf("cbor: unsupported additional info %d", info)
}

func cborDecodeValue(data []byte, pos int) (any, int, error) {
	if pos >= len(data) {
		return nil, pos, fmt.Errorf("cbor: unexpected end")
	}
	initial := data[pos]
	major := initial >> 5
	info := initial & 0x1f
	if major == 7 {
		switch info {
		case 20:
			return false, pos + 1, nil
		case 21:
			return true, pos + 1, nil
		case 22, 23:
			return nil, pos + 1, nil
		case 25:
			if pos+3 > len(data) {
				return nil, pos, fmt.Errorf("cbor: unexpected end")
			}
			bits := uint16(binary.BigEndian.Uint16(data[pos+1:]))
			return float16ToFloat64(bits), pos + 3, nil
		case 26:
			if pos+5 > len(data) {
				return nil, pos, fmt.Errorf("cbor: unexpected end")
			}
			return float64(math.Float32frombits(binary.BigEndian.Uint32(data[pos+1:]))), pos + 5, nil
		case 27:
			if pos+9 > len(data) {
				return nil, pos, fmt.Errorf("cbor: unexpected end")
			}
			return math.Float64frombits(binary.BigEndian.Uint64(data[pos+1:])), pos + 9, nil
		}
		_, _, next, err := cborReadHead(data, pos)
		return nil, next, err
	}
	_, value, next, err := cborReadHead(data, pos)
	if err != nil {
		return nil, pos, err
	}
	switch major {
	case 0:
		return int64(value), next, nil
	case 1:
		return -1 - int64(value), next, nil
	case 2:
		if next+int(value) > len(data) {
			return nil, pos, fmt.Errorf("cbor: bytes out of range")
		}
		raw := make([]byte, value)
		copy(raw, data[next:next+int(value)])
		return raw, next + int(value), nil
	case 3:
		if next+int(value) > len(data) {
			return nil, pos, fmt.Errorf("cbor: string out of range")
		}
		return string(data[next : next+int(value)]), next + int(value), nil
	case 4:
		items := make([]any, 0, value)
		for range value {
			item, npos, err := cborDecodeValue(data, next)
			if err != nil {
				return nil, pos, err
			}
			items = append(items, item)
			next = npos
		}
		return items, next, nil
	case 5:
		out := map[string]any{}
		for range value {
			keyVal, npos, err := cborDecodeValue(data, next)
			if err != nil {
				return nil, pos, err
			}
			next = npos
			item, npos2, err := cborDecodeValue(data, next)
			if err != nil {
				return nil, pos, err
			}
			next = npos2
			out[strVal(keyVal)] = item
		}
		return out, next, nil
	case 6:
		// tag: decode underlying value
		return cborDecodeValue(data, next)
	}
	return nil, next, nil
}

func cborUnmarshal(data []byte) (any, error) {
	value, _, err := cborDecodeValue(data, 0)
	return value, err
}

func float16ToFloat64(bits uint16) float64 {
	sign := (bits >> 15) & 1
	exponent := int((bits >> 10) & 0x1f)
	fraction := int(bits & 0x3ff)
	var value float64
	switch exponent {
	case 0:
		value = math.Ldexp(float64(fraction), -24)
	case 31:
		if fraction == 0 {
			value = math.Inf(1)
		} else {
			value = math.NaN()
		}
	default:
		value = math.Ldexp(float64(fraction+1024), exponent-25)
	}
	if sign == 1 {
		value = -value
	}
	return value
}
