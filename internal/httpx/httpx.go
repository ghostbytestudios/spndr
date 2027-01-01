package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const MaxBody = 10 * 1024 * 1024

type Extra map[string]any

func JSON(w http.ResponseWriter, status int, body any) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(body); err != nil {
		status = http.StatusInternalServerError
		buffer.Reset()
		buffer.WriteString(`{"error":{"type":"internal","message":"The response could not be written."}}`)
	}
	payload := bytes.TrimRight(buffer.Bytes(), "\n")
	header := w.Header()
	header.Set("Content-Type", "application/json; charset=utf-8")
	header.Set("Content-Length", strconv.Itoa(len(payload)))
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

func Fail(w http.ResponseWriter, status int, kind, message string, extra ...Extra) {
	JSON(w, status, map[string]any{"error": failure{kind: kind, message: message, extra: extra}})
}

type failure struct {
	kind    string
	message string
	extra   []Extra
}

func (f failure) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	write := func(separator byte, name string, value any) error {
		out.WriteByte(separator)
		if err := encoder.Encode(name); err != nil {
			return err
		}
		out.WriteByte(':')
		return encoder.Encode(value)
	}
	if err := errors.Join(write('{', "type", f.kind), write(',', "message", f.message)); err != nil {
		return nil, err
	}
	for _, fields := range f.extra {
		for _, name := range slices.Sorted(maps.Keys(fields)) {
			if err := write(',', name, fields[name]); err != nil {
				return nil, err
			}
		}
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

var ErrTooLarge = fmt.Errorf("Request body exceeds %d bytes.", MaxBody)

func Body(r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, ErrTooLarge
	}
	return raw, nil
}

func Decode(r *http.Request, into any) error {
	raw, err := Body(r, MaxBody)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if !json.Valid(raw) {
		return core.Errorf("bad_request", "Request body is not JSON.")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return core.Errorf("bad_request", "The request body is not valid: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}
