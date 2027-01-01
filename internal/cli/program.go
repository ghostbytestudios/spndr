package cli

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/daemon"
	"github.com/ghostbytestudios/spndr/internal/keystore"
	"github.com/ghostbytestudios/spndr/internal/store"
)

const pollEvery = 400 * time.Millisecond

const rootTrailer = `
Global options, before or after the command:
  --json           print JSON on stdout
  --home <dir>     config directory (default: ~/.spndr, or $SPNDR_HOME)

Examples:
  spndr keys add openai
  spndr apps add cursor
  spndr caps set cursor daily 5
  spndr caps set cursor --daily 5 --monthly 40
  spndr start
  spndr log --tail 20
  spndr usage --by day
  spndr workflows run triage --input "Hello" --wait
  spndr sessions revoke

`

func program() *command {
	filters := []option{{name: "since", value: "date"}, {name: "until", value: "date"},
		{name: "csv", value: "file", help: "write CSV to a file, or - for stdout"}}
	root := &command{
		name:    "spndr",
		help:    "Local-first API key and spend-cap proxy for AI providers.",
		trailer: rootTrailer,
		subs: []*command{
			{name: "start", help: "Start the local proxy on 127.0.0.1", run: start, options: []option{
				{name: "port", value: "port", help: "port to bind"},
				{name: "foreground", help: "stay in this terminal instead of detaching"}}},
			{name: "stop", help: "Stop the local proxy", run: stop},
			{name: "status", help: "Show whether the local proxy is running", run: showStatus},
			{name: "keys", help: "Provider keys, stored in the OS keychain", subs: []*command{
				{name: "add", help: "Store a provider key", run: keysAdd,
					args:    []argument{{name: "provider", help: core.ProviderNames()}},
					options: []option{{name: "key", value: "key", help: "the key (a terminal prompt is used when this is omitted)"}}},
				{name: "list", help: "Show whether each provider key is set, never the key itself", run: keysList},
				{name: "remove", help: "Delete a provider key from the keychain", run: keysRemove, args: []argument{{name: "provider"}}}}},
			{name: "apps", help: "Local apps and their spndr_ tokens", subs: []*command{
				{name: "add", help: "Create an app and print its token once", run: appsAdd,
					args: []argument{{name: "name", help: "lowercase name, for example cursor"}}},
				{name: "list", help: "List apps, hints, and caps", run: appsList},
				{name: "remove", help: "Delete an app token. Usage history is kept.", run: appsRemove, args: []argument{{name: "name"}}}}},
			{name: "caps", help: "Daily and monthly spend caps", subs: []*command{
				{name: "set", help: "Set a daily cap, a monthly cap, or both", run: capsSet,
					args: []argument{{name: "app"}, {name: "period", help: "daily or monthly", optional: true},
						{name: "amount", help: "dollars, for example 5 or 12.50", optional: true}},
					options: []option{{name: "daily", value: "usd", help: "daily cap in USD"},
						{name: "monthly", value: "usd", help: "monthly cap in USD"}}},
				{name: "get", help: "Show the caps for one app", run: capsGet, args: []argument{{name: "app"}}},
				{name: "clear", help: "Remove caps. With no flags, both periods are cleared.", run: capsClear,
					args: []argument{{name: "app"}},
					options: []option{{name: "daily", help: "clear only the daily cap"},
						{name: "monthly", help: "clear only the monthly cap"}}}}},
			{name: "log", help: "Show the local usage log. Request and response text is never stored.", run: showLog,
				options: append([]option{{name: "tail", value: "n", help: "number of rows", fallback: "20"},
					{name: "follow", help: "keep printing new rows"}, {name: "app", value: "name"}, {name: "provider", value: "provider"},
					{name: "status", value: "status", help: "ok, error, or rejected"}}, filters...)},
			{name: "usage", help: "Summarize spend by app, provider, model, or day", run: showUsage,
				options: append([]option{{name: "by", value: "group", help: "app, provider, model, or day", fallback: "app"},
					{name: "app", value: "name"}, {name: "provider", value: "provider"}, {name: "model", value: "model"}}, filters...)},
			{name: "approvals", help: "Ask before a request whose estimate is above a dollar amount", subs: []*command{
				{name: "set", help: "Hold requests above a dollar amount until someone approves them", run: approvalsSet,
					args: []argument{{name: "app"}},
					options: []option{{name: "above", value: "usd", help: "ask when the estimate is above this many dollars", required: true},
						{name: "timeout", value: "seconds", help: "deny the request after this many seconds", fallback: "120"}}},
				{name: "clear", help: "Stop asking for this app", run: approvalsClear, args: []argument{{name: "app"}}}}},
			{name: "approve", help: "Allow or deny a held request", run: approve,
				args: []argument{{name: "id", help: "approval id", optional: true},
					{name: "decision", help: "allow or deny", optional: true}},
				options: []option{{name: "watch", help: "print held requests until you stop spndr"}}},
			{name: "sessions", help: "Dashboard browser sessions", subs: []*command{
				{name: "revoke", help: "End every dashboard session. Browsers have to pair again.", run: sessionsRevoke}}},
			{name: "pair", help: "Print a one-time code for the local dashboard", run: pairBrowser},
			{name: "service", help: "Run Spndr at login", subs: []*command{
				{name: "install", help: "Install a per-user launchd or systemd unit", run: serviceInstall},
				{name: "uninstall", help: "Remove the per-user login service", run: serviceUninstall}}},
		},
	}
	root.subs = append(root.subs, switchyardCommands()...)
	return root.link()
}

func start(c *call) error {
	config, err := core.EnsureConfig(c.home)
	if err != nil {
		return err
	}
	port := config.Port
	if c.has("port") {
		if port, err = parsePort(c.options["port"]); err != nil {
			return err
		}
	}
	state, err := c.startDaemon(port, c.has("foreground"))
	if err != nil || state == nil {
		return err
	}
	return c.emit(fmt.Sprintf("Spndr is listening on http://127.0.0.1:%d (pid %d).", state.Port, state.PID), struct {
		OK      bool   `json:"ok"`
		Running bool   `json:"running"`
		PID     int    `json:"pid"`
		Host    string `json:"host"`
		Port    int    `json:"port"`
	}{true, true, state.PID, core.DefaultHost, state.Port})
}

func stop(c *call) error {
	result, err := stopDaemon(c.home)
	if err != nil {
		return err
	}
	line := "Spndr is not running."
	if result.Stopped {
		line = "Stopped Spndr."
		if result.PID != nil {
			line = fmt.Sprintf("Stopped Spndr (pid %d).", *result.PID)
		}
	}
	return c.emit(line, result)
}

func showStatus(c *call) error {
	status := daemonStatus(c.home)
	line := "Spndr is not running."
	if status.Running {
		line = fmt.Sprintf("Spndr is running at http://127.0.0.1:%d (pid %d).", *status.Port, *status.PID)
	}
	return c.emit(line, status)
}

func keysAdd(c *call) error {
	provider, err := core.ParseProvider(c.arg(0))
	if err != nil {
		return err
	}
	info := core.Info(provider)
	if info.Auth == core.AuthNone {
		return usageError(info.Label + " does not use a provider key.")
	}
	secret, given := c.options["key"]
	if !given {
		if secret, err = promptSecret(c.session, info.Label+" key: "); err != nil {
			return err
		}
	}
	var saved struct {
		Backend string `json:"backend"`
	}
	if _, err := c.fetch("POST", "/keys/"+string(provider), map[string]string{"key": strings.TrimSpace(secret)}, &saved); err != nil {
		return err
	}
	human := fmt.Sprintf("Stored the %s key in the OS keychain (service \"spndr\"). It is not written to disk.", info.Label)
	if saved.Backend == "memory" {
		c.fail("spndr: SPNDR_KEYSTORE=memory stores this key in plaintext under the Spndr home directory. Tests only.\n")
		human = fmt.Sprintf("Stored the %s key in the test keystore.", info.Label)
	} else {
		saved.Backend = "keychain"
	}
	return c.emit(human, struct {
		OK       bool          `json:"ok"`
		Provider core.Provider `json:"provider"`
		Backend  string        `json:"backend"`
	}{true, provider, saved.Backend})
}

func keysList(c *call) error {
	var payload struct {
		Keys []keystore.KeyStatus `json:"keys"`
	}
	raw, err := c.fetch("GET", "/keys", nil, &payload)
	if err != nil {
		return err
	}
	lines := make([]string, len(payload.Keys))
	for i, key := range payload.Keys {
		hint := ""
		if key.Hint != nil {
			hint = *key.Hint
		}
		switch {
		case key.Set:
			lines[i] = fmt.Sprintf("%s\tset\t····%s", key.Provider, hint)
		case !key.Configured:
			lines[i] = fmt.Sprintf("%s\tnot configured", key.Provider)
		case !key.Required:
			lines[i] = fmt.Sprintf("%s\tnot required", key.Provider)
		default:
			lines[i] = fmt.Sprintf("%s\tnot set", key.Provider)
		}
	}
	return c.emit(strings.Join(lines, "\n"), raw)
}

func keysRemove(c *call) error {
	provider, err := core.ParseProvider(c.arg(0))
	if err != nil {
		return err
	}
	var payload struct {
		Removed bool `json:"removed"`
	}
	raw, err := c.fetch("DELETE", "/keys/"+string(provider), nil, &payload)
	if err != nil {
		return err
	}
	human := fmt.Sprintf("No %s key was stored.", core.Info(provider).Label)
	if payload.Removed {
		human = fmt.Sprintf("Removed the %s key from the keychain.", core.Info(provider).Label)
	}
	return c.emit(human, raw)
}

func appsAdd(c *call) error {
	var created struct {
		App      string            `json:"app"`
		Token    string            `json:"token"`
		BaseURLs map[string]string `json:"baseUrls"`
	}
	raw, err := c.fetch("POST", "/apps", map[string]string{"name": c.arg(0)}, &created)
	if err != nil {
		return err
	}
	return c.emit(fmt.Sprintf(`Added app %s.

App token (shown once):

  %s

Point the app at Spndr and use this token as the API key:

  OPENAI_BASE_URL=%s
  OPENAI_API_KEY=%s

The token is stored as a hash. Spndr cannot show it again.`, created.App, created.Token, created.BaseURLs["openai"], created.Token), raw)
}

func appsList(c *call) error {
	var payload struct {
		Apps []struct {
			Name       string   `json:"name"`
			TokenHint  string   `json:"tokenHint"`
			DailyUSD   *float64 `json:"dailyUsd"`
			MonthlyUSD *float64 `json:"monthlyUsd"`
			CreatedAt  string   `json:"createdAt"`
		} `json:"apps"`
	}
	raw, err := c.fetch("GET", "/apps", nil, &payload)
	if err != nil {
		return err
	}
	human := "No apps yet. Add one with: spndr apps add <name>"
	if len(payload.Apps) > 0 {
		rows := make([][]string, len(payload.Apps))
		for i, app := range payload.Apps {
			rows[i] = []string{app.Name, app.TokenHint, usdOrNone(app.DailyUSD), usdOrNone(app.MonthlyUSD), app.CreatedAt}
		}
		human = table([]string{"app", "token", "daily", "monthly", "created"}, rows)
	}
	return c.emit(human, raw)
}

func appsRemove(c *call) error {
	raw, err := c.request("DELETE", appPath(c.arg(0), ""), nil)
	if err != nil {
		return err
	}
	return c.emit(fmt.Sprintf("Removed app %s. Its token no longer works.", c.arg(0)), raw)
}

func capsSet(c *call) error {
	type update struct {
		period string
		usd    float64
	}
	var updates []update
	for _, period := range []string{"daily", "monthly"} {
		if c.has(period) {
			usd, err := parseUSD(c.options[period])
			if err != nil {
				return err
			}
			updates = append(updates, update{period, usd})
		}
	}
	if len(c.args) > 1 {
		if len(updates) > 0 {
			return usageError("Use either `daily <amount>` or the --daily/--monthly flags, not both.")
		}
		if c.arg(1) != "daily" && c.arg(1) != "monthly" {
			return usageError("The period is daily or monthly.")
		}
		if len(c.args) < 3 {
			return usageError("Missing the dollar amount.")
		}
		usd, err := parseUSD(c.arg(2))
		if err != nil {
			return err
		}
		updates = append(updates, update{c.arg(1), usd})
	}
	if len(updates) == 0 {
		return usageError("Set a cap with `spndr caps set <app> daily 5` or --daily / --monthly.")
	}
	body := map[string]float64{}
	lines := make([]string, len(updates))
	for i, change := range updates {
		body[change.period+"Usd"] = change.usd
		lines[i] = fmt.Sprintf("Set the %s cap for %s to %s.", change.period, c.arg(0), core.FormatUSD(toMicros(change.usd)))
	}
	raw, err := c.request("PUT", appPath(c.arg(0), "/caps"), body)
	if err != nil {
		return err
	}
	return c.emit(strings.Join(lines, "\n"), raw)
}

func capsGet(c *call) error {
	var saved struct {
		DailyUSD   *float64 `json:"dailyUsd"`
		MonthlyUSD *float64 `json:"monthlyUsd"`
	}
	raw, err := c.fetch("GET", appPath(c.arg(0), "/caps"), nil, &saved)
	if err != nil {
		return err
	}
	return c.emit(fmt.Sprintf("%s: daily %s, monthly %s", c.arg(0), usdOrNone(saved.DailyUSD), usdOrNone(saved.MonthlyUSD)), raw)
}

func capsClear(c *call) error {
	var periods []string
	for _, period := range []string{"daily", "monthly"} {
		if c.has(period) {
			periods = append(periods, period)
		}
	}
	if len(periods) == 0 {
		periods = []string{"daily", "monthly"}
	}
	body := map[string]any{}
	for _, period := range periods {
		body[period+"Usd"] = nil
	}
	if _, err := c.request("PUT", appPath(c.arg(0), "/caps"), body); err != nil {
		return err
	}
	return c.emit(fmt.Sprintf("Cleared %s cap for %s.", strings.Join(periods, " and "), c.arg(0)), struct {
		OK      bool     `json:"ok"`
		App     string   `json:"app"`
		Cleared []string `json:"cleared"`
	}{true, c.arg(0), periods})
}

func (c *call) filter(tail int) (url.Values, error) {
	query := url.Values{"tail": {strconv.Itoa(tail)}}
	if provider := c.options["provider"]; provider != "" {
		if _, err := core.ParseProvider(provider); err != nil {
			return nil, err
		}
	}
	if c.has("status") {
		switch c.options["status"] {
		case "ok", "error", "rejected":
		default:
			return nil, usageError("--status must be ok, error, or rejected.")
		}
	}
	for _, name := range []string{"app", "provider", "model", "status"} {
		if value := c.options[name]; value != "" {
			query.Set(name, value)
		}
	}
	for name, parse := range map[string]func(string) (string, error){"since": parseSince, "until": parseUntil} {
		if value := c.options[name]; value != "" {
			parsed, err := parse(value)
			if err != nil {
				return nil, err
			}
			query.Set(name, parsed)
		}
	}
	return query, nil
}

func showLog(c *call) error {
	if c.has("follow") && (c.json || c.options["csv"] != "") {
		return usageError("Follow mode prints text. Omit --json and --csv.")
	}
	tail, err := parseTail(c.options["tail"])
	if err != nil {
		return err
	}
	query, err := c.filter(tail)
	if err != nil {
		return err
	}
	rows, err := c.log(query)
	if err != nil {
		return err
	}
	if file := c.options["csv"]; file != "" {
		return c.csv(file, logCSV(rows), len(rows))
	}
	if c.has("follow") {
		return c.followLog(query, rows)
	}
	lines := make([]string, len(rows))
	for i, row := range rows {
		lines[i] = logLine(row)
	}
	human := "No usage yet."
	if len(rows) > 0 {
		human = strings.Join(lines, "\n")
	}
	return c.emit(human, struct {
		OK      bool               `json:"ok"`
		Entries []daemon.UsageView `json:"entries"`
	}{true, rows})
}

func logCSV(rows []daemon.UsageView) string {
	cells := [][]string{{"time", "app", "provider", "model", "input_tokens", "output_tokens", "cost_usd", "cost_micros",
		"cost_source", "status", "http_status", "request_id"}}
	for _, row := range rows {
		cells = append(cells, []string{
			row.CreatedAt, row.App, row.Provider, row.Model, strconv.FormatInt(row.InputTokens, 10),
			strconv.FormatInt(row.OutputTokens, 10), plainNumber(row.CostUSD), strconv.FormatInt(row.CostMicros, 10),
			row.CostSource, row.Status, strconv.Itoa(row.HTTPStatus), row.RequestID,
		})
	}
	return core.ToCSV(cells)
}

func (c *call) followLog(query url.Values, rows []daemon.UsageView) error {
	ctx, cancel := untilInterrupt()
	defer cancel()
	query.Set("order", "asc")
	query.Set("after", "0")
	query.Set("afterId", "")
	if len(rows) == 0 {
		query.Set("after", core.ISO(time.Now()))
	}
	for {
		for _, row := range rows {
			c.write(logLine(row) + "\n")
			query.Set("after", row.CreatedAt)
			query.Set("afterId", row.ID)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pollEvery):
		}
		var err error
		if rows, err = c.log(query); err != nil {
			return err
		}
	}
}

func showUsage(c *call) error {
	by := c.options["by"]
	switch by {
	case "app", "provider", "model", "day":
	default:
		return usageError("--by must be app, provider, model, or day.")
	}
	query, err := c.filter(10_000)
	if err != nil {
		return err
	}
	query.Set("by", by)
	groups, err := c.usage(query)
	if err != nil {
		return err
	}
	if file := c.options["csv"]; file != "" {
		cells := [][]string{{"bucket", "requests", "input_tokens", "output_tokens", "cost_usd", "cost_micros"}}
		for _, group := range groups {
			cells = append(cells, []string{
				group.Bucket, strconv.FormatInt(group.Requests, 10), strconv.FormatInt(group.InputTokens, 10),
				strconv.FormatInt(group.OutputTokens, 10), plainNumber(core.MicrosToUSD(group.CostMicros)),
				strconv.FormatInt(group.CostMicros, 10),
			})
		}
		return c.csv(file, core.ToCSV(cells), len(groups))
	}
	type priced struct {
		store.UsageGroup
		CostUSD float64 `json:"costUsd"`
	}
	with := func(group store.UsageGroup) priced { return priced{group, core.MicrosToUSD(group.CostMicros)} }
	line := func(group store.UsageGroup) []string {
		return []string{group.Bucket, strconv.FormatInt(group.Requests, 10), strconv.FormatInt(group.InputTokens, 10),
			strconv.FormatInt(group.OutputTokens, 10), core.FormatUSD(group.CostMicros)}
	}
	rows, views := make([][]string, len(groups)), make([]priced, len(groups))
	for i, group := range groups {
		rows[i], views[i] = line(group), with(group)
	}
	sum := total(groups)
	human := fmt.Sprintf("No spend yet for %s.", by)
	if len(groups) > 0 {
		headers := []string{"bucket", "requests", "input", "output", "cost"}
		human = table(headers, rows) + "\n" + table(headers, [][]string{line(sum)})
	}
	return c.emit(fmt.Sprintf("Spend by %s (UTC)\n\n%s", by, human), struct {
		OK     bool     `json:"ok"`
		By     string   `json:"by"`
		Groups []priced `json:"groups"`
		Total  priced   `json:"total"`
	}{true, by, views, with(sum)})
}

func approvalsSet(c *call) error {
	above, err := parseUSD(c.options["above"])
	if err != nil {
		return err
	}
	seconds, err := strconv.ParseInt(c.options["timeout"], 10, 64)
	if err != nil || seconds < 1 {
		return usageError("--timeout is a whole number of seconds, at least 1.")
	}
	raw, err := c.request("PUT", appPath(c.arg(0), "/approval"), map[string]any{"aboveUsd": above, "timeoutSeconds": seconds})
	if err != nil {
		return err
	}
	return c.emit(fmt.Sprintf("%s: ask before a request above %s. Denied after %ds.", c.arg(0), core.FormatUSD(toMicros(above)), seconds), raw)
}

func approvalsClear(c *call) error {
	if _, err := c.request("PUT", appPath(c.arg(0), "/approval"), map[string]any{"aboveUsd": nil}); err != nil {
		return err
	}
	return c.emit(fmt.Sprintf("Cleared the approval rule for %s.", c.arg(0)), struct {
		OK  bool   `json:"ok"`
		App string `json:"app"`
	}{true, c.arg(0)})
}

func approve(c *call) error {
	if c.has("watch") {
		return c.watchApprovals()
	}
	id, decision := c.arg(0), c.arg(1)
	word, ok := map[string]string{"allow": "Allowed", "deny": "Denied"}[decision]
	if id == "" || !ok {
		return usageError("Use `spndr approve <id> allow`, `spndr approve <id> deny`, or `spndr approve --watch`.")
	}
	raw, err := c.request("POST", "/approvals/"+url.PathEscape(id), map[string]string{"decision": decision})
	if err != nil {
		return err
	}
	return c.emit(fmt.Sprintf("%s %s.", word, id), raw)
}

func (c *call) watchApprovals() error {
	ctx, cancel := untilInterrupt()
	defer cancel()
	c.write("Watching for held requests. Ctrl+C stops. Approve one with: spndr approve <id> allow\n")
	seen := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pollEvery):
		}
		var payload struct {
			Approvals []struct {
				ID          string  `json:"id"`
				App         string  `json:"app"`
				Model       string  `json:"model"`
				EstimateUSD float64 `json:"estimateUsd"`
			} `json:"approvals"`
		}
		if _, err := c.fetch("GET", "/approvals?status=pending", nil, &payload); err != nil {
			return err
		}
		for _, row := range payload.Approvals {
			if !seen[row.ID] {
				seen[row.ID] = true
				c.write(fmt.Sprintf("%s  %s  %s  %s\n", row.ID, row.App, row.Model, core.FormatUSD(toMicros(row.EstimateUSD))))
			}
		}
	}
}

func sessionsRevoke(c *call) error {
	revoked, err := daemon.RevokeSessions(c.home, time.Now())
	if err != nil {
		return err
	}
	human := "No dashboard sessions were active."
	if revoked > 0 {
		plural := "s"
		if revoked == 1 {
			plural = ""
		}
		human = fmt.Sprintf("Revoked %d dashboard session%s. Pair again with: spndr pair", revoked, plural)
	}
	return c.emit(human, struct {
		OK      bool `json:"ok"`
		Revoked int  `json:"revoked"`
	}{true, revoked})
}

func pairBrowser(c *call) error {
	config, err := core.EnsureConfig(c.home)
	if err != nil {
		return err
	}
	code, err := daemon.CreatePairingCode(c.home, time.Now())
	if err != nil {
		return err
	}
	return c.emit(fmt.Sprintf("Pairing code (shown once): %s\nOpen http://127.0.0.1:%d/ui and enter it there.", code, config.Port), struct {
		OK   bool   `json:"ok"`
		Code string `json:"code"`
	}{true, code})
}

func serviceInstall(c *call) error {
	result, err := installService(c.home)
	if err != nil {
		return err
	}
	human := fmt.Sprintf("Wrote %s. %s", result.File, result.Detail)
	if result.Loaded {
		human = fmt.Sprintf("Installed %s and started it.", result.File)
	}
	return c.emit(human, result)
}

func serviceUninstall(c *call) error {
	result, err := uninstallService(c.home)
	if err != nil {
		return err
	}
	human := fmt.Sprintf("No service file at %s.", result.File)
	if result.Removed {
		human = fmt.Sprintf("Removed %s.", result.File)
	}
	return c.emit(human, result)
}
