package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/daemon"
	"github.com/ghostbytestudios/spndr/internal/store"
)

var localClient = &http.Client{Transport: &http.Transport{}}

func (s *session) request(method, path string, body any) (json.RawMessage, error) {
	state := readState(s.home)
	if state == nil || !processAlive(state.PID) {
		return nil, usageError("Spndr is not running. Start it with: spndr start")
	}
	token := daemon.ReadAdminToken(s.home)
	if token == "" {
		return nil, usageError("Spndr has no admin token in its home directory. Start the daemon with: spndr start")
	}
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(raw)
	}
	request, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d/api/v1%s", state.Port, path), payload)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := localClient.Do(request)
	if err != nil {
		var wrapped *url.Error
		if errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		return nil, usageError(fmt.Sprintf("Could not reach the Spndr daemon on 127.0.0.1:%d. %s", state.Port, err))
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= 400 {
		var failure struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &failure) != nil || failure.Error.Message == "" {
			return nil, usageError(fmt.Sprintf("The daemon returned %d.", response.StatusCode))
		}
		return nil, usageError(failure.Error.Message)
	}
	return raw, nil
}

func (s *session) fetch(method, path string, body, into any) (json.RawMessage, error) {
	raw, err := s.request(method, path, body)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return nil, usageError("The daemon sent an answer that this version of spndr cannot read.")
	}
	return raw, nil
}

func (s *session) log(query url.Values) ([]daemon.UsageView, error) {
	var payload struct {
		Entries []daemon.UsageView `json:"entries"`
	}
	_, err := s.fetch("GET", "/log?"+query.Encode(), nil, &payload)
	return payload.Entries, err
}

func (s *session) usage(query url.Values) ([]store.UsageGroup, error) {
	var payload struct {
		Groups []store.UsageGroup `json:"groups"`
	}
	_, err := s.fetch("GET", "/usage?"+query.Encode(), nil, &payload)
	return payload.Groups, err
}

func appPath(name, tail string) string { return "/apps/" + url.PathEscape(name) + tail }

func toMicros(usd float64) int64 {
	micros, _ := core.USDToMicros(usd)
	return micros
}
