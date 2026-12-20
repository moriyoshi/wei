package otlpintake

import (
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	resv1 "go.opentelemetry.io/proto/otlp/resource/v1"
)

// cut makes s valid UTF-8 and at most n bytes, at a character boundary.
func cut(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s[max(0, len(s)-utf8.UTFMax):]) {
		s = s[:len(s)-1]
	}
	return s
}

// attrs keeps the attributes that pass the limits: at most max, a key of at most TelemetryMaxAttrKey bytes, none
// under the prefix of the daemon's own, a key only once, a value as text-like as it was but at most
// TelemetryMaxAttrValue bytes (a list or a map becomes its JSON, cut). The count of what was left out is added
// to d.Attributes.
func attrs(in []*commonv1.KeyValue, max int, d *api.TelemetryDropped) []*commonv1.KeyValue {
	if len(in) == 0 {
		return nil
	}
	out := make([]*commonv1.KeyValue, 0, min(len(in), max))
	seen := map[string]struct{}{}
	for _, kv := range in {
		if kv == nil || kv.Key == "" || api.IsDaemonAttr(kv.Key) {
			if kv != nil && kv.Key != "" {
				d.Attributes++
			}
			continue
		}
		if len(kv.Key) > api.TelemetryMaxAttrKey || len(out) >= max {
			d.Attributes++
			continue
		}
		key := cut(kv.Key, api.TelemetryMaxAttrKey)
		if _, dup := seen[key]; dup {
			d.Attributes++
			continue
		}
		seen[key] = struct{}{}
		var val *commonv1.AnyValue
		switch v := kv.Value.GetValue().(type) {
		case *commonv1.AnyValue_StringValue:
			val = &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: cut(v.StringValue, api.TelemetryMaxAttrValue)}}
		case *commonv1.AnyValue_BoolValue, *commonv1.AnyValue_IntValue:
			val = kv.Value
		case *commonv1.AnyValue_DoubleValue:
			if math.IsNaN(v.DoubleValue) || math.IsInf(v.DoubleValue, 0) {
				val = &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: anyString(kv.Value, 16)}}
			} else {
				val = kv.Value
			}
		case nil:
			continue
		default:
			val = &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: anyString(kv.Value, api.TelemetryMaxAttrValue)}}
		}
		out = append(out, &commonv1.KeyValue{Key: key, Value: val})
	}
	return out
}

func strAttr(k, v string) *commonv1.KeyValue {
	return &commonv1.KeyValue{Key: k, Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: v}}}
}

func attrValue(in []*commonv1.KeyValue, key string) string {
	for _, kv := range in {
		if kv.Key == key {
			if s, ok := kv.Value.GetValue().(*commonv1.AnyValue_StringValue); ok {
				return s.StringValue
			}
		}
	}
	return ""
}

// resource keeps what a guest said of the resource and adds what the daemon knows. The daemon's attributes
// are last, and the guest cannot have any of the same name.
func (in *Intake) resource(r *resv1.Resource, d *api.TelemetryDropped) *resv1.Resource {
	var a []*commonv1.KeyValue
	if r != nil {
		a = attrs(r.Attributes, api.TelemetryMaxAttributes, d)
	}
	a = append(a, strAttr(api.TelemetryAttrEnvironment, in.env), strAttr(api.TelemetryAttrMachine, in.machine))
	return &resv1.Resource{Attributes: a}
}

// scope keeps a scope's name and version.
func scope(s *commonv1.InstrumentationScope) *commonv1.InstrumentationScope {
	if s == nil {
		return nil
	}
	return &commonv1.InstrumentationScope{Name: cut(s.Name, api.TelemetryMaxName), Version: cut(s.Version, 64)}
}

func seriesKey(name string, res, pt []*commonv1.KeyValue) uint64 {
	h := fnv.New64a()
	w := func(s string) { h.Write([]byte(s)); h.Write([]byte{0}) }
	w(name)
	for _, set := range [][]*commonv1.KeyValue{res, pt} {
		kvs := make([]string, 0, len(set))
		for _, kv := range set {
			if api.IsDaemonAttr(kv.Key) {
				continue
			}
			kvs = append(kvs, kv.Key+"="+anyString(kv.Value, api.TelemetryMaxAttrValue))
		}
		sort.Strings(kvs)
		for _, s := range kvs {
			w(s)
		}
		w("|")
	}
	return h.Sum64()
}
