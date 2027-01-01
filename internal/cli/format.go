package cli

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/daemon"
	"github.com/ghostbytestudios/spndr/internal/store"
)

var (
	dollarShape = regexp.MustCompile(`^\d+(\.\d{1,6})?$`)
	digits      = regexp.MustCompile(`^\d+$`)
	dayShape    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

func parseUSD(input string) (float64, error) {
	cleaned := strings.TrimPrefix(strings.TrimSpace(input), "$")
	value, err := strconv.ParseFloat(cleaned, 64)
	if !dollarShape.MatchString(cleaned) || err != nil {
		return 0, usageError(fmt.Sprintf("%q is not a dollar amount. Use a number like 5 or 12.50.", input))
	}
	return value, nil
}

func parsePort(input string) (int, error) {
	if !digits.MatchString(input) {
		return 0, usageError(fmt.Sprintf("%q is not a port.", input))
	}
	port, err := strconv.Atoi(input)
	if err != nil || port < 1 || port > 65535 {
		return 0, usageError("Ports are between 1 and 65535.")
	}
	return port, nil
}

func parseTail(input string) (int, error) {
	if !digits.MatchString(input) {
		return 0, usageError("--tail needs a positive number.")
	}
	value, err := strconv.Atoi(input)
	if err != nil || value < 1 || value > 1000 {
		return 0, usageError("--tail must be between 1 and 1000.")
	}
	return value, nil
}

func parseDate(input, endOfDay string) (string, error) {
	invalid := usageError(fmt.Sprintf("%q is not a date. Use YYYY-MM-DD or an ISO timestamp.", input))
	if dayShape.MatchString(input) {
		if _, err := time.Parse(time.DateOnly, input); err != nil {
			return "", invalid
		}
		return input + endOfDay, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04Z07:00"} {
		if parsed, err := time.Parse(layout, input); err == nil {
			return core.ISO(parsed), nil
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if parsed, err := time.ParseInLocation(layout, input, time.Local); err == nil {
			return core.ISO(parsed), nil
		}
	}
	return "", invalid
}

func parseSince(input string) (string, error) { return parseDate(input, "T00:00:00.000Z") }
func parseUntil(input string) (string, error) { return parseDate(input, "T23:59:59.999Z") }

func usdOrNone(usd *float64) string {
	if usd == nil {
		return "none"
	}
	return core.FormatUSD(toMicros(*usd))
}

func logLine(row daemon.UsageView) string {
	cost := core.FormatUSD(row.CostMicros)
	if row.CostSource == "estimate" {
		cost = "~" + cost
	}
	return strings.Join([]string{
		row.CreatedAt, row.App, row.Provider, row.Model,
		fmt.Sprintf("in %d", row.InputTokens), fmt.Sprintf("out %d", row.OutputTokens),
		cost, row.Status, strconv.Itoa(row.HTTPStatus),
	}, "  ")
}

func table(headers []string, rows [][]string) string {
	widths := make([]int, len(headers))
	for _, row := range append([][]string{headers}, rows...) {
		for i, cell := range row {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	format := func(row []string) string {
		cells := make([]string, len(row))
		for i, cell := range row {
			cells[i] = cell + strings.Repeat(" ", widths[i]-utf8.RuneCountInString(cell))
		}
		return strings.TrimRight(strings.Join(cells, "  "), " ")
	}
	rule := make([]string, len(headers))
	for i, width := range widths {
		rule[i] = strings.Repeat("-", width)
	}
	lines := []string{format(headers), format(rule)}
	for _, row := range rows {
		lines = append(lines, format(row))
	}
	return strings.Join(lines, "\n")
}

func plainNumber(value float64) string { return strconv.FormatFloat(value, 'f', -1, 64) }

func (s *session) csv(file, csv string, rows int) error {
	if s.json {
		return usageError("Choose either --json or --csv.")
	}
	if file == "-" {
		s.write(csv)
		return nil
	}
	if err := os.WriteFile(file, []byte(csv), 0o600); err != nil {
		return err
	}
	s.write(fmt.Sprintf("Wrote %d rows to %s.\n", rows, file))
	return nil
}

func total(groups []store.UsageGroup) store.UsageGroup {
	sum := store.UsageGroup{Bucket: "total"}
	for _, group := range groups {
		sum.Requests += group.Requests
		sum.InputTokens += group.InputTokens
		sum.OutputTokens += group.OutputTokens
		sum.CostMicros += group.CostMicros
	}
	return sum
}
