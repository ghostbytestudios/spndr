package switchyard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/httpx"
)

type problem struct {
	status  int
	message string
}

func (p *problem) Error() string { return p.message }

func fail(status int, format string, args ...any) error {
	return &problem{status: status, message: fmt.Sprintf(format, args...)}
}

func bad(format string, args ...any) error { return fail(http.StatusBadRequest, format, args...) }

func missing(what string) error { return fail(http.StatusNotFound, "%s not found.", what) }

func conflict(format string, args ...any) error {
	return fail(http.StatusConflict, format, args...)
}

var errorTypes = map[int]string{
	400: "bad_request", 401: "unauthorized", 403: "forbidden", 404: "not_found", 409: "conflict", 413: "too_large", 503: "unavailable",
}

var publicCodes = map[int]string{
	400: "invalid_request", 401: "unauthorized", 403: "forbidden", 404: "not_found", 409: "conflict", 413: "too_large",
}

func (s *Service) explain(err error) (int, string) {
	var known *problem
	if errors.As(err, &known) {
		return known.status, known.message
	}
	if errors.Is(err, httpx.ErrTooLarge) {
		return http.StatusRequestEntityTooLarge, "The request body is too large."
	}
	var coded *core.Error
	if errors.As(err, &coded) {
		switch coded.Code {
		case "keychain", "keystore":
			return http.StatusServiceUnavailable, coded.Message
		default:
			return http.StatusBadRequest, coded.Message
		}
	}
	s.log("error", "Switchyard: "+err.Error())
	return http.StatusInternalServerError, "Spndr could not complete the request. The daemon log has the cause."
}

func (s *Service) writeError(w http.ResponseWriter, err error) {
	status, message := s.explain(err)
	kind := errorTypes[status]
	if kind == "" {
		kind = "internal"
	}
	httpx.Fail(w, status, kind, message)
}

func (s *Service) writePublicError(w http.ResponseWriter, err error) {
	status, message := s.explain(err)
	code := publicCodes[status]
	if code == "" {
		code = "error"
	}
	httpx.JSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": message}})
}

func readBody(r *http.Request, limit int64, into any) error {
	raw, err := httpx.Body(r, limit)
	if errors.Is(err, httpx.ErrTooLarge) {
		return fail(http.StatusRequestEntityTooLarge, "The request body is larger than %d KB.", limit/1024)
	}
	if err != nil {
		return bad("The request body could not be read.")
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if err := decode(raw, into); err != nil {
		var wrong *json.UnmarshalTypeError
		if errors.As(err, &wrong) && wrong.Field != "" {
			return bad("The field %q has the wrong type.", wrong.Field)
		}
		return bad("The request body must be JSON.")
	}
	return nil
}
