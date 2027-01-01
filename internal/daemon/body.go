package daemon

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/ghostbytestudios/spndr/internal/core"
)

type field struct {
	name  string
	value json.RawMessage
}

type object struct {
	fields    []field
	repeated  bool
	positions map[string]int
}

func parseObject(raw []byte) *object {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	out := &object{positions: map[string]int{}}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil
		}
		name, ok := token.(string)
		if !ok {
			return nil
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil
		}
		if _, seen := out.positions[name]; seen {
			out.repeated = true
		}
		out.set(name, value)
	}
	return out
}

func (o *object) set(name string, value json.RawMessage) {
	if at, ok := o.positions[name]; ok {
		o.fields[at].value = value
		return
	}
	o.positions[name] = len(o.fields)
	o.fields = append(o.fields, field{name: name, value: value})
}

func (o *object) setInt(name string, value int64) {
	o.set(name, json.RawMessage(strconv.FormatInt(value, 10)))
}

func (o *object) get(name string) json.RawMessage {
	if at, ok := o.positions[name]; ok {
		return o.fields[at].value
	}
	return nil
}

func (o *object) child(name string) *object {
	if nested := parseObject(o.get(name)); nested != nil {
		return nested
	}
	return &object{positions: map[string]int{}}
}

func (o *object) bytes() []byte {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, item := range o.fields {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(quote(item.name))
		out.WriteByte(':')
		out.Write(item.value)
	}
	out.WriteByte('}')
	return out.Bytes()
}

func quote(text string) []byte {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(text)
	return bytes.TrimRight(out.Bytes(), "\n")
}

type preparedBody struct {
	raw    []byte
	json   any
	record map[string]any
	object *object
	stream bool
}

func prepareBody(provider core.Provider, raw []byte, contentType, path string) preparedBody {
	body := preparedBody{raw: raw}
	if len(raw) == 0 || (!strings.Contains(contentType, "json") && raw[0] != '{' && raw[0] != '[') {
		return body
	}
	if json.Unmarshal(raw, &body.json) != nil {
		body.json = nil
		return body
	}
	record, ok := body.json.(map[string]any)
	if !ok {
		return body
	}
	object := parseObject(raw)
	if object == nil {
		return body
	}
	body.record, body.object = record, object
	if object.repeated {
		body.raw = object.bytes()
	}
	body.stream = record["stream"] == true
	if body.stream && core.Info(provider).StreamUsage && core.IsChatCompletions(path) {
		options, _ := record["stream_options"].(map[string]any)
		if options["include_usage"] != true {
			nested := object.child("stream_options")
			nested.set("include_usage", json.RawMessage("true"))
			object.set("stream_options", nested.bytes())
			body.raw = object.bytes()
		}
	}
	return body
}
