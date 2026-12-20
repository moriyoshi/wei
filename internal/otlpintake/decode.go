// Package otlpintake is how the daemon takes in OpenTelemetry that a machine's applications sent: the guest
// agent hands over the bytes of each OTLP/HTTP request without looking inside, and everything is decoded and
// checked here, because a guest is not trusted. What comes out is what may be stored: logs as records of the
// machine's log (source "otlp"), and traces and metrics as OTLP protobuf again, rebuilt from what passed.
//
// What is checked, per machine: the size and rate of what is taken, how many attributes and how long, how many
// events, the ids of spans, the number of different series of metrics, and times that are far from the
// host's (they are given the arrival time, and flagged). The machine and the environment on everything
// are the daemon's: attributes a guest sends under the prefix "wei." are removed and the
// daemon's own are set.
package otlpintake

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// maxResources bounds the resource entries of one request.
const maxResources = 256

// recursion bounds the nesting of values (arrays and maps in attributes), against a body made to be deep.
const recursion = 32

var (
	pbOpts   = proto.UnmarshalOptions{RecursionLimit: recursion, DiscardUnknown: true}
	jsonOpts = protojson.UnmarshalOptions{DiscardUnknown: true, RecursionLimit: recursion}
)

// ErrNotOTLP is what a body that does not decode is.
var ErrNotOTLP = errors.New("the body is not a valid OTLP request")

// resourceField is the field of a request that holds the resources (field 1 of the three kinds).
var jsonKeys = map[byte][]string{
	'L': {"resourceLogs", "resource_logs"},
	'T': {"resourceSpans", "resource_spans"},
	'M': {"resourceMetrics", "resource_metrics"},
}

// splitProto gives the encoded resources of a request: field 1 of each of the three export requests.
func splitProto(body []byte) ([][]byte, error) {
	var out [][]byte
	for len(body) > 0 {
		num, typ, n := protowire.ConsumeTag(body)
		if n < 0 {
			return nil, ErrNotOTLP
		}
		body = body[n:]
		if num == 1 && typ == protowire.BytesType {
			v, n := protowire.ConsumeBytes(body)
			if n < 0 {
				return nil, ErrNotOTLP
			}
			if len(out) >= maxResources {
				return out, nil
			}
			out = append(out, v)
			body = body[n:]
			continue
		}
		n = protowire.ConsumeFieldValue(num, typ, body)
		if n < 0 {
			return nil, ErrNotOTLP
		}
		body = body[n:]
	}
	return out, nil
}

// splitJSON gives the resources of an OTLP/JSON request as protobuf messages' JSON, with the ids made base64
// (OTLP/JSON writes them as hex, which a protobuf JSON reader does not take).
func splitJSON(sig byte, body []byte) ([][]byte, error) {
	var top map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&top); err != nil {
		return nil, ErrNotOTLP
	}
	var arr []json.RawMessage
	for _, k := range jsonKeys[sig] {
		if raw, ok := top[k]; ok {
			if err := json.Unmarshal(raw, &arr); err != nil {
				return nil, ErrNotOTLP
			}
			break
		}
	}
	if len(arr) > maxResources {
		arr = arr[:maxResources]
	}
	out := make([][]byte, 0, len(arr))
	for _, raw := range arr {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, ErrNotOTLP
		}
		if !hexToBase64(v, 0) {
			return nil, ErrNotOTLP
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, ErrNotOTLP
		}
		out = append(out, b)
	}
	return out, nil
}

// hexToBase64 rewrites traceId, spanId and parentSpanId of a decoded JSON value from hex to base64. It
// reports false for a value nested deeper than makes sense.
func hexToBase64(v any, depth int) bool {
	if depth > 64 {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			switch k {
			case "traceId", "spanId", "parentSpanId", "trace_id", "span_id", "parent_span_id":
				if s, ok := e.(string); ok {
					if b, err := hex.DecodeString(s); err == nil {
						x[k] = base64.StdEncoding.EncodeToString(b)
					}
				}
				continue
			}
			if !hexToBase64(e, depth+1) {
				return false
			}
		}
	case []any:
		for _, e := range x {
			if !hexToBase64(e, depth+1) {
				return false
			}
		}
	}
	return true
}

// decodeResources decodes the resources of a request into msgs, one new message each.
func decodeResources(sig byte, isJSON bool, body []byte, newMsg func() proto.Message, add func(proto.Message)) (bad int, err error) {
	var parts [][]byte
	if isJSON {
		parts, err = splitJSON(sig, body)
	} else {
		parts, err = splitProto(body)
	}
	if err != nil {
		return 0, err
	}
	for _, p := range parts {
		m := newMsg()
		if isJSON {
			err = jsonOpts.Unmarshal(p, m)
		} else {
			err = pbOpts.Unmarshal(p, m)
		}
		if err != nil {
			bad++
			continue
		}
		add(m)
	}
	return bad, nil
}

// wrap makes an export request of encoded resources (field 1, repeated).
func wrap(parts [][]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = protowire.AppendTag(out, 1, protowire.BytesType)
		out = protowire.AppendBytes(out, p)
	}
	return out
}

// anyString is the text of a value: a string as it is, a number or a boolean written out, and anything
// larger (a list, a map, bytes) as its JSON, cut to max bytes.
func anyString(v *commonv1.AnyValue, max int) string {
	if v == nil {
		return ""
	}
	var s string
	switch x := v.Value.(type) {
	case *commonv1.AnyValue_StringValue:
		s = x.StringValue
	case *commonv1.AnyValue_BoolValue:
		s = fmt.Sprint(x.BoolValue)
	case *commonv1.AnyValue_IntValue:
		s = fmt.Sprint(x.IntValue)
	case *commonv1.AnyValue_DoubleValue:
		s = fmt.Sprint(x.DoubleValue)
	case nil:
	default:
		b, err := protojson.MarshalOptions{}.Marshal(v)
		if err != nil {
			return ""
		}
		s = string(b)
	}
	return cut(s, max)
}

// AnyString is the text of a value (see anyString), cut to max bytes.
func AnyString(v *commonv1.AnyValue, max int) string { return anyString(v, max) }

// ParseProto decodes a request of protobuf that this package built (the resources of an export request) into the
// messages given by newMsg and add. For stores that keep what was checked.
func ParseProto(data []byte, newMsg func() proto.Message, add func(proto.Message)) error {
	parts, err := splitProto(data)
	if err != nil {
		return err
	}
	for _, p := range parts {
		m := newMsg()
		if err := pbOpts.Unmarshal(p, m); err != nil {
			return err
		}
		add(m)
	}
	return nil
}
