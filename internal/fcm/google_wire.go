package fcm

// Field numbers follow Chromium's google_apis/gcm/protocol schemas:
// https://chromium.googlesource.com/chromium/src/+/main/google_apis/gcm/protocol/
// Only the fields used by this receiver are encoded; unknown fields are skipped.
import (
	"fmt"
	"google.golang.org/protobuf/encoding/protowire"
)

type wireField struct {
	number protowire.Number
	kind   protowire.Type
	data   []byte
	value  uint64
}

func wireBytes(b []byte, field protowire.Number, value []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(b, field, protowire.BytesType), value)
}
func wireString(b []byte, field protowire.Number, value string) []byte {
	return wireBytes(b, field, []byte(value))
}
func wireInt(b []byte, field protowire.Number, value uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(b, field, protowire.VarintType), value)
}
func wireFixed(b []byte, field protowire.Number, value uint64) []byte {
	return protowire.AppendFixed64(protowire.AppendTag(b, field, protowire.Fixed64Type), value)
}
func wireFields(b []byte) ([]wireField, error) {
	var out []wireField
	for len(b) > 0 {
		number, kind, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]
		f := wireField{number: number, kind: kind}
		switch kind {
		case protowire.BytesType:
			f.data, n = protowire.ConsumeBytes(b)
		case protowire.VarintType:
			f.value, n = protowire.ConsumeVarint(b)
		case protowire.Fixed64Type:
			f.value, n = protowire.ConsumeFixed64(b)
		default:
			n = protowire.ConsumeFieldValue(number, kind, b)
		}
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		if kind == protowire.StartGroupType || kind == protowire.EndGroupType {
			return nil, fmt.Errorf("unsupported protobuf group")
		}
		out = append(out, f)
		b = b[n:]
	}
	return out, nil
}
