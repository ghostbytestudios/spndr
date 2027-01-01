package daemon

import (
	"net/url"
	"strings"

	"github.com/ghostbytestudios/spndr/internal/core"
)

type providerRoute struct {
	provider core.Provider
	rest     string
}

func matchProvider(path string) (providerRoute, bool) {
	trimmed, ok := strings.CutPrefix(path, "/")
	if !ok {
		return providerRoute{}, false
	}
	name, rest, _ := strings.Cut(trimmed, "/")
	provider, err := core.ParseProvider(name)
	if err != nil {
		return providerRoute{}, false
	}
	return providerRoute{provider: provider, rest: "/" + rest}, true
}

func joinUpstream(base, rest, query string) string {
	if !strings.HasPrefix(rest, "/") {
		rest = "/" + rest
	}
	target := strings.TrimRight(base, "/") + rest
	if query != "" {
		target += "?" + query
	}
	return target
}

func cleanPath(escaped string) string {
	escaped = strings.ReplaceAll(escaped, "\\", "/")
	if !strings.HasPrefix(escaped, "/") {
		escaped = "/" + escaped
	}
	parts := strings.Split(escaped[1:], "/")
	out := make([]string, 0, len(parts))
	for i, part := range parts {
		last := i == len(parts)-1
		switch strings.ToLower(strings.ReplaceAll(strings.ToLower(part), "%2e", ".")) {
		case ".":
			if last {
				out = append(out, "")
			}
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, part)
		}
	}
	return "/" + strings.Join(out, "/")
}

func withoutQueryKey(raw, name string) string {
	if raw == "" {
		return ""
	}
	kept := make([]string, 0, 4)
	for _, pair := range strings.Split(raw, "&") {
		key, _, _ := strings.Cut(pair, "=")
		if decoded, err := url.QueryUnescape(key); err == nil && decoded == name {
			continue
		}
		kept = append(kept, pair)
	}
	return strings.Join(kept, "&")
}

func loopbackHost(header string) bool {
	host := strings.ToLower(strings.TrimSpace(header))
	for _, name := range []string{"127.0.0.1", "localhost", "[::1]"} {
		if host == name {
			return true
		}
		if port, ok := strings.CutPrefix(host, name+":"); ok {
			return validPort(port)
		}
	}
	return false
}

func validPort(text string) bool {
	if text == "" || len(text) > 5 {
		return false
	}
	port := 0
	for _, digit := range text {
		if digit < '0' || digit > '9' {
			return false
		}
		port = port*10 + int(digit-'0')
	}
	return port >= 1 && port <= 65535
}
