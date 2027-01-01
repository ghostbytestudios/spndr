package switchyard

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const (
	maxVariable  = 20_000
	maxSecret    = 16_000
	maxKeys      = 20
	maxKeyName   = 60
	maxToolBody  = 100_000
	maxToolURL   = 2000
	maxSchema    = 20_000
	syncTimeout  = 60 * time.Second
	syncPatience = 15 * time.Second
)

var (
	plainName      = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	toolName       = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}(\.[a-z][a-z0-9_]{0,39})?$`)
	hostName       = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)
	headerName     = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,80}$")
	queryName      = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)
	hasScheme      = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://`)
	webAddress     = regexp.MustCompile(`(?i)^https?://`)
	wholeAddress   = regexp.MustCompile(`(?i)^https?://[^\s]+$`)
	blockedHeaders = []string{"host", "content-length", "transfer-encoding", "connection"}
	toolMethods    = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
)

func duplicateName(err error) bool { return err != nil && strings.Contains(err.Error(), "UNIQUE") }

type variable struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Value       string `json:"value"`
	Description string `json:"description"`
	UpdatedAt   string `json:"updatedAt"`
}

func (s *Service) variables() ([]variable, error) {
	return collect(s.db, func(row scanner) (variable, error) {
		var v variable
		return v, row.Scan(&v.ID, &v.Name, &v.Value, &v.Description, &v.UpdatedAt)
	}, "SELECT id, name, value, description, updated_at FROM variables ORDER BY name")
}

func (s *Service) saveVariable(id string, input variable) (*variable, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !plainName.MatchString(input.Name) {
		return nil, bad("Use lowercase letters, digits and _ for variable names.")
	}
	if utf8.RuneCountInString(input.Value) > maxVariable {
		return nil, bad("The value of a variable can have %d characters at most.", maxVariable)
	}
	description, err := cleanDescription(input.Description)
	if err != nil {
		return nil, bad("The description of a variable can have %d characters at most.", maxDescription)
	}
	input.Description, input.UpdatedAt = description, core.ISO(time.Now())
	err = s.tx(func(tx *sql.Tx) error {
		if id == "" {
			input.ID = core.NewID()
			_, err = tx.Exec("INSERT INTO variables (id, name, value, description, updated_at) VALUES (?, ?, ?, ?, ?)",
				input.ID, input.Name, input.Value, input.Description, input.UpdatedAt)
		} else {
			input.ID = id
			var found bool
			found, err = affected(tx.Exec("UPDATE variables SET name = ?, value = ?, description = ?, updated_at = ? WHERE id = ?",
				input.Name, input.Value, input.Description, input.UpdatedAt, id))
			if err == nil && !found {
				return missing("Variable")
			}
		}
		if duplicateName(err) {
			return conflict("A variable with the name %q exists already.", input.Name)
		}
		if err != nil {
			return err
		}
		return audit(tx, "", "variable.set", input.Name, nil)
	})
	return &input, err
}

func (s *Service) deleteNamed(table, id, what, action string) (string, error) {
	var name string
	err := s.tx(func(tx *sql.Tx) error {
		err := tx.QueryRow("DELETE FROM "+table+" WHERE id = ? RETURNING name", id).Scan(&name)
		if notFound(err) {
			return missing(what)
		}
		if err != nil {
			return err
		}
		return audit(tx, "", action, id, map[string]any{"name": name})
	})
	return name, err
}

func connectionAccount(id string) string { return "switchyard.connection." + id }

func webhookAccount(id string) string { return "switchyard.webhook." + id }

func (s *Service) forgetSecret(account string) {
	if _, err := s.deps.Keys.Delete(account); err != nil {
		s.log("warn", "Switchyard could not remove a secret: "+err.Error())
	}
}

func hint(secret string) string {
	if len(secret) >= 16 {
		return "…" + secret[len(secret)-4:]
	}
	return "…"
}

type connection struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Host      string `json:"host"`
	Param     string `json:"param"`
	Hint      string `json:"hint"`
	CreatedAt string `json:"createdAt"`
	UsedBy    int    `json:"usedBy"`
}

type connectionRequest struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Host   string `json:"host"`
	Param  string `json:"param"`
	Secret string `json:"secret"`
}

const connectionColumns = "SELECT id, name, kind, host, param, hint, created_at FROM connections"

func scanConnection(row scanner) (connection, error) {
	var c connection
	return c, row.Scan(&c.ID, &c.Name, &c.Kind, &c.Host, &c.Param, &c.Hint, &c.CreatedAt)
}

func (s *Service) connections() ([]connection, error) {
	list, err := collect(s.db, scanConnection, connectionColumns+" ORDER BY created_at DESC, rowid DESC")
	if err != nil || len(list) == 0 {
		return list, err
	}
	uses := map[string]int{}
	graphs, err := collect(s.db, func(row scanner) (string, error) {
		var text string
		return text, row.Scan(&text)
	}, "SELECT v.graph FROM workflows w JOIN workflow_versions v ON v.workflow_id = w.id AND v.version = w.current_version")
	if err != nil {
		return nil, err
	}
	for _, text := range graphs {
		parsed, err := parseGraph([]byte(text))
		if err != nil {
			return nil, err
		}
		ids := parsed.connections()
		slices.Sort(ids)
		for _, id := range slices.Compact(ids) {
			uses[id]++
		}
	}
	linked, err := collect(s.db, func(row scanner) (string, error) {
		var id string
		return id, row.Scan(&id)
	}, `SELECT connection_id FROM custom_tools WHERE connection_id IS NOT NULL
		UNION ALL SELECT connection_id FROM mcp_servers WHERE connection_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	for _, id := range linked {
		uses[id]++
	}
	for index := range list {
		list[index].UsedBy = uses[list[index].ID]
	}
	return list, nil
}

func (s *Service) connectionByID(id string) (*connection, error) {
	c, err := scanConnection(s.db.QueryRow(connectionColumns+" WHERE id = ?", id))
	if notFound(err) {
		return nil, missing("Connection")
	}
	return &c, err
}

func (s *Service) connectionIDs() (map[string]bool, error) {
	ids, err := collect(s.db, func(row scanner) (string, error) {
		var id string
		return id, row.Scan(&id)
	}, "SELECT id FROM connections")
	known := map[string]bool{}
	for _, id := range ids {
		known[id] = true
	}
	return known, err
}

func normalizeHost(typed string) (string, error) {
	text := strings.ToLower(strings.TrimSpace(typed))
	if text == "" {
		return "", bad("A connection needs a host, for example api.example.com.")
	}
	host := text
	if hasScheme.MatchString(text) {
		parsed, err := url.Parse(text)
		if err != nil {
			return "", bad("The host is not a valid address.")
		}
		host = parsed.Host
	} else {
		host, _, _ = strings.Cut(text, "/")
	}
	if !hostName.MatchString(host) {
		return "", bad("Type the host only, for example api.example.com or api.example.com:8443.")
	}
	return host, nil
}

func (r connectionRequest) clean() (connectionRequest, error) {
	r.Name, r.Param, r.Secret = strings.TrimSpace(r.Name), strings.TrimSpace(r.Param), strings.TrimSpace(r.Secret)
	if !plainName.MatchString(r.Name) {
		return r, bad("Use lowercase letters, digits and _ for the connection name.")
	}
	switch r.Kind {
	case "bearer":
		r.Param = ""
	case "header":
		if !headerName.MatchString(r.Param) {
			return r, bad("Set a header name, for example X-API-Key.")
		}
		if slices.Contains(blockedHeaders, strings.ToLower(r.Param)) {
			return r, bad("A connection cannot set the %s header.", r.Param)
		}
	case "query":
		if !queryName.MatchString(r.Param) {
			return r, bad("Set a query parameter name, for example api_key.")
		}
	case "basic":
		if r.Param == "" || strings.Contains(r.Param, ":") || utf8.RuneCountInString(r.Param) > 200 {
			return r, bad("Set a user name without a colon.")
		}
	default:
		return r, bad("No connection type has the id %q.", r.Kind)
	}
	if strings.ContainsAny(r.Secret, "\r\n\x00") {
		return r, bad("A secret is one line of text.")
	}
	if len(r.Secret) > maxSecret {
		return r, bad("The secret is too long.")
	}
	var err error
	r.Host, err = normalizeHost(r.Host)
	return r, err
}

func (s *Service) saveConnection(id string, request connectionRequest) (*connection, error) {
	request, err := request.clean()
	if err != nil {
		return nil, err
	}
	creating := id == ""
	if creating {
		if request.Secret == "" {
			return nil, bad("A connection needs a secret value.")
		}
		id = core.NewID()
	} else {
		current, err := s.connectionByID(id)
		if err != nil {
			return nil, err
		}
		if request.Secret == "" && request.Host != current.Host {
			return nil, bad("Type the secret again when you change the host.")
		}
	}
	taken, err := exists(s.db, "SELECT 1 FROM connections WHERE name = ? AND id != ?", request.Name, id)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, conflict("A connection with the name %q exists already.", request.Name)
	}
	if request.Secret != "" {
		if err := s.deps.Keys.Set(connectionAccount(id), request.Secret); err != nil {
			return nil, err
		}
	}
	err = s.tx(func(tx *sql.Tx) error {
		details := map[string]any{"name": request.Name, "kind": request.Kind, "host": request.Host}
		if creating {
			if _, err := tx.Exec("INSERT INTO connections (id, name, kind, host, param, hint, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
				id, request.Name, request.Kind, request.Host, request.Param, hint(request.Secret), core.ISO(time.Now())); err != nil {
				return err
			}
			return audit(tx, "", "connection.added", id, details)
		}
		if _, err := tx.Exec("UPDATE connections SET name = ?, kind = ?, host = ?, param = ?, hint = CASE WHEN ? = '' THEN hint ELSE ? END WHERE id = ?",
			request.Name, request.Kind, request.Host, request.Param, request.Secret, hint(request.Secret), id); err != nil {
			return err
		}
		return audit(tx, "", "connection.changed", id, details)
	})
	if err != nil {
		if creating {
			s.forgetSecret(connectionAccount(id))
		}
		return nil, err
	}
	return s.connectionByID(id)
}

func (s *Service) deleteConnection(id string) error {
	if _, err := s.deleteNamed("connections", id, "Connection", "connection.removed"); err != nil {
		return err
	}
	s.forgetSecret(connectionAccount(id))
	return nil
}

func (s *Service) openConnection(id string) (*engineConnection, error) {
	c, err := s.connectionByID(id)
	if err != nil {
		if status, _ := s.explain(err); status == 404 {
			return nil, nil
		}
		return nil, err
	}
	secret, err := s.deps.Keys.Get(connectionAccount(id))
	if err != nil {
		return nil, err
	}
	if secret == "" {
		return nil, conflict("The secret of the connection %q is not in the keychain. Type the secret again on the Connectors page.", c.Name)
	}
	return &engineConnection{Name: c.Name, Kind: c.Kind, Host: c.Host, Param: c.Param, Secret: secret}, nil
}

type customTool struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Method       string          `json:"method"`
	URL          string          `json:"url"`
	Parameters   json.RawMessage `json:"parameters"`
	Headers      json.RawMessage `json:"headers"`
	Body         string          `json:"body"`
	ConnectionID *string         `json:"connectionId"`
}

func (s *Service) customTools() ([]customTool, error) {
	return collect(s.db, scanTool, "SELECT id, name, description, method, url, parameters, headers, body, connection_id FROM custom_tools ORDER BY name")
}

func scanTool(row scanner) (customTool, error) {
	var t customTool
	var parameters, headers string
	err := row.Scan(&t.ID, &t.Name, &t.Description, &t.Method, &t.URL, &parameters, &headers, &t.Body, &t.ConnectionID)
	t.Parameters, t.Headers = json.RawMessage(parameters), json.RawMessage(headers)
	return t, err
}

func reservedTool(name string) bool { return name == httpTool || isSampleTool(name) }

func reservedPrefix(prefix string) bool {
	if prefix == "http" {
		return true
	}
	return slices.ContainsFunc(sampleTools, func(tool struct{ Name, Description string }) bool { return strings.HasPrefix(tool.Name, prefix+".") })
}

func cleanParameters(raw json.RawMessage) (string, error) {
	if text := string(raw); text == "" || text == "null" || text == `""` {
		return `{"type":"object","properties":{}}`, nil
	}
	var fields map[string]any
	if decode(raw, &fields) != nil {
		return "", bad("The parameters must be a JSON Schema object.")
	}
	if fields["type"] != "object" {
		return "", bad(`The parameters schema must have "type": "object".`)
	}
	if len(raw) > maxSchema {
		return "", bad("The parameters schema is too large.")
	}
	return string(raw), nil
}

func cleanHeaders(raw json.RawMessage) (string, error) {
	if text := string(raw); text == "" || text == "null" {
		return "{}", nil
	}
	var fields map[string]any
	if decode(raw, &fields) != nil {
		return "", bad("The headers must be a JSON object of names and values.")
	}
	for name, value := range fields {
		if !headerName.MatchString(name) {
			return "", bad("%q is not a valid header name.", name)
		}
		if _, ok := value.(string); !ok {
			return "", bad("The header %s must have a text value.", name)
		}
	}
	return string(raw), nil
}

func (s *Service) checkConnection(id *string) (*string, error) {
	if id == nil || *id == "" {
		return nil, nil
	}
	known, err := s.connectionIDs()
	if err == nil && !known[*id] {
		err = bad("The connection does not exist.")
	}
	return id, err
}

func (s *Service) saveTool(id string, t customTool) (*customTool, error) {
	t.Name, t.Description, t.URL = strings.TrimSpace(t.Name), strings.TrimSpace(t.Description), strings.TrimSpace(t.URL)
	if !toolName.MatchString(t.Name) {
		return nil, bad("Use lowercase letters, digits and _ for the tool name. One dot is permitted, for example tickets.create.")
	}
	if reservedTool(t.Name) {
		return nil, bad("The name %q is a built-in tool.", t.Name)
	}
	if t.Description == "" || utf8.RuneCountInString(t.Description) > 500 {
		return nil, bad("A tool needs a description of 500 characters or less. The model reads it to decide when to call the tool.")
	}
	if !slices.Contains(toolMethods, t.Method) {
		return nil, bad("The method %q is not available.", t.Method)
	}
	if !webAddress.MatchString(t.URL) && !strings.HasPrefix(t.URL, "{{") {
		return nil, bad("The URL must start with http:// or https://.")
	}
	if utf8.RuneCountInString(t.URL) > maxToolURL {
		return nil, bad("The URL is too long.")
	}
	if utf8.RuneCountInString(t.Body) > maxToolBody {
		return nil, bad("The body is too long.")
	}
	parameters, err := cleanParameters(t.Parameters)
	if err != nil {
		return nil, err
	}
	headers, err := cleanHeaders(t.Headers)
	if err != nil {
		return nil, err
	}
	if t.ConnectionID, err = s.checkConnection(t.ConnectionID); err != nil {
		return nil, err
	}
	creating := id == ""
	if creating {
		id = core.NewID()
	}
	err = s.tx(func(tx *sql.Tx) error {
		if prefix, _, dotted := strings.Cut(t.Name, "."); dotted {
			clash, err := exists(tx, "SELECT 1 FROM mcp_servers WHERE name = ?", prefix)
			if err != nil {
				return err
			}
			if clash {
				return bad("The name %q is an MCP server. Use a different first part for the tool name.", prefix)
			}
		}
		now := core.ISO(time.Now())
		var err error
		if creating {
			_, err = tx.Exec(`INSERT INTO custom_tools (id, name, description, method, url, parameters, headers, body, connection_id, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, t.Name, t.Description, t.Method, t.URL, parameters, headers, t.Body, t.ConnectionID, now)
		} else {
			var found bool
			found, err = affected(tx.Exec(`UPDATE custom_tools SET name = ?, description = ?, method = ?, url = ?, parameters = ?, headers = ?, body = ?,
				connection_id = ?, updated_at = ? WHERE id = ?`, t.Name, t.Description, t.Method, t.URL, parameters, headers, t.Body, t.ConnectionID, now, id))
			if err == nil && !found {
				return missing("Tool")
			}
		}
		if duplicateName(err) {
			return conflict("A tool with the name %q exists already.", t.Name)
		}
		if err != nil {
			return err
		}
		return audit(tx, "", "custom_tool.saved", id, map[string]any{"name": t.Name, "method": t.Method})
	})
	if err != nil {
		return nil, err
	}
	saved, err := scanTool(s.db.QueryRow("SELECT id, name, description, method, url, parameters, headers, body, connection_id FROM custom_tools WHERE id = ?", id))
	return &saved, err
}

type mcpTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type mcpServer struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	URL          string    `json:"url"`
	ConnectionID *string   `json:"connectionId"`
	Status       string    `json:"status"`
	Error        *string   `json:"error"`
	Tools        []mcpTool `json:"tools"`
	SyncedAt     *string   `json:"syncedAt"`
	stored       json.RawMessage
}

const mcpColumns = "SELECT id, name, url, connection_id, status, error, tools, synced_at FROM mcp_servers"

func scanServer(row scanner) (mcpServer, error) {
	server := mcpServer{Tools: []mcpTool{}}
	var tools string
	if err := row.Scan(&server.ID, &server.Name, &server.URL, &server.ConnectionID, &server.Status, &server.Error, &tools, &server.SyncedAt); err != nil {
		return server, err
	}
	server.stored = json.RawMessage(tools)
	return server, json.Unmarshal(server.stored, &server.Tools)
}

func (s *Service) mcpServers() ([]mcpServer, error) {
	return collect(s.db, scanServer, mcpColumns+" ORDER BY name")
}

func (s *Service) mcpServer(id string) (*mcpServer, error) {
	server, err := scanServer(s.db.QueryRow(mcpColumns+" WHERE id = ?", id))
	if notFound(err) {
		return nil, missing("MCP server")
	}
	return &server, err
}

type mcpRequest struct {
	Name         string  `json:"name"`
	URL          string  `json:"url"`
	ConnectionID *string `json:"connectionId"`
}

func (s *Service) saveServer(request mcpRequest) (*mcpServer, error) {
	name, address := strings.TrimSpace(request.Name), strings.TrimSpace(request.URL)
	if !plainName.MatchString(name) {
		return nil, bad("Use lowercase letters, digits and _ for the server name.")
	}
	if reservedPrefix(name) {
		return nil, bad("The name %q is in use by the built-in tools.", name)
	}
	if !wholeAddress.MatchString(address) || len(address) > maxToolURL {
		return nil, bad("The URL must start with http:// or https://.")
	}
	link, err := s.checkConnection(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	var id string
	err = s.tx(func(tx *sql.Tx) error {
		clash, err := exists(tx, "SELECT 1 FROM custom_tools WHERE substr(name, 1, ?) = ?", len(name)+1, name+".")
		if err != nil {
			return err
		}
		if clash {
			return bad("A custom tool has a name that starts with %q. Use a different server name.", name+".")
		}
		if err := tx.QueryRow(`INSERT INTO mcp_servers (id, name, url, connection_id, status, created_at) VALUES (?, ?, ?, ?, 'pending', ?)
			ON CONFLICT(name) DO UPDATE SET url = excluded.url, connection_id = excluded.connection_id, status = 'pending', error = NULL RETURNING id`,
			core.NewID(), name, address, link, core.ISO(time.Now())).Scan(&id); err != nil {
			return err
		}
		return audit(tx, "", "mcp_server.saved", id, map[string]any{"name": name, "url": address})
	})
	if err != nil {
		return nil, err
	}
	return s.syncServer(id)
}

func (s *Service) syncServer(id string) (*mcpServer, error) {
	found, err := affected(s.db.Exec("UPDATE mcp_servers SET status = 'pending', error = NULL WHERE id = ?", id))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, missing("MCP server")
	}
	finished := make(chan struct{})
	if s.background(func() {
		defer close(finished)
		s.listServer(id)
	}) {
		select {
		case <-finished:
		case <-time.After(syncPatience):
		}
	}
	return s.mcpServer(id)
}

func (s *Service) listServer(id string) {
	server, err := s.mcpServer(id)
	if err != nil {
		return
	}
	var tools []map[string]any
	err = func() error {
		var link *engineConnection
		if server.ConnectionID != nil {
			if link, err = s.openConnection(*server.ConnectionID); err != nil {
				return err
			}
		}
		ctx, stop := context.WithTimeout(s.ctx, syncTimeout)
		defer stop()
		var reply struct {
			OK    bool             `json:"ok"`
			Tools []map[string]any `json:"tools"`
			Error string           `json:"error"`
		}
		request := map[string]any{"url": server.URL, "connection": link, "net": map[string]any{"allowPrivate": s.deps.Config().Switchyard.PrivateHosts}}
		if err := s.engine.ask(ctx, "mcp-list", request, &reply); err != nil {
			return err
		}
		if !reply.OK {
			return bad("%s", reply.Error)
		}
		tools = reply.Tools
		return nil
	}()
	if err != nil {
		_, message := s.explain(err)
		_, err = s.db.Exec("UPDATE mcp_servers SET status = 'error', error = ? WHERE id = ? AND url = ?", cutRunes(core.Redact(message), 500), id, server.URL)
	} else {
		if tools == nil {
			tools = []map[string]any{}
		}
		_, err = s.db.Exec("UPDATE mcp_servers SET status = 'ok', error = NULL, tools = ?, synced_at = ? WHERE id = ? AND url = ?",
			encode(tools), core.ISO(time.Now()), id, server.URL)
	}
	if err != nil {
		s.log("error", "Switchyard could not store the tools of an MCP server: "+err.Error())
	}
}

type apiKey struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Hint       string  `json:"hint"`
	CreatedAt  string  `json:"createdAt"`
	LastUsedAt *string `json:"lastUsedAt"`
}

func (s *Service) apiKeys() ([]apiKey, error) {
	return collect(s.db, func(row scanner) (apiKey, error) {
		var key apiKey
		return key, row.Scan(&key.ID, &key.Name, &key.Hint, &key.CreatedAt, &key.LastUsedAt)
	}, "SELECT id, name, hint, created_at, last_used_at FROM api_keys ORDER BY created_at DESC, rowid DESC")
}

func (s *Service) createKey(name string) (*apiKey, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", bad("An API key needs a name.")
	}
	if utf8.RuneCountInString(name) > maxKeyName {
		return nil, "", bad("The name of an API key has a maximum of %d characters.", maxKeyName)
	}
	raw := "sy_" + core.RandomString(24)
	key := apiKey{ID: core.NewID(), Name: name, Hint: raw[:7], CreatedAt: core.ISO(time.Now())}
	err := s.tx(func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRow("SELECT COUNT(*) FROM api_keys").Scan(&count); err != nil {
			return err
		}
		if count >= maxKeys {
			return conflict("Switchyard can have %d API keys. Revoke a key that you do not use.", maxKeys)
		}
		if _, err := tx.Exec("INSERT INTO api_keys (id, name, hash, hint, created_at) VALUES (?, ?, ?, ?, ?)",
			key.ID, key.Name, core.HashToken(raw), key.Hint, key.CreatedAt); err != nil {
			return err
		}
		return audit(tx, "", "api_key.created", key.ID, map[string]any{"name": name})
	})
	return &key, raw, err
}

func (s *Service) useKey(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fail(401, `Send a Switchyard API key as "Authorization: Bearer <key>".`)
	}
	var id string
	var used *string
	err := s.db.QueryRow("SELECT id, last_used_at FROM api_keys WHERE hash = ?", core.HashToken(raw)).Scan(&id, &used)
	if notFound(err) {
		return fail(401, "Invalid or revoked API key.")
	}
	if err != nil {
		return err
	}
	now := time.Now()
	if used == nil || *used < core.ISO(now.Add(-time.Minute)) {
		_, err = s.db.Exec("UPDATE api_keys SET last_used_at = ? WHERE id = ?", core.ISO(now), id)
	}
	return err
}
