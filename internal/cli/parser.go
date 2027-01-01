package cli

import (
	"fmt"
	"slices"
	"strings"
)

type argument struct {
	name     string
	help     string
	optional bool
}

func (a argument) term() string {
	if a.optional {
		return "[" + a.name + "]"
	}
	return "<" + a.name + ">"
}

type option struct {
	name     string
	value    string
	help     string
	fallback string
	required bool
}

func (o option) flags() string {
	if o.value == "" {
		return "--" + o.name
	}
	return "--" + o.name + " <" + o.value + ">"
}

type command struct {
	name    string
	help    string
	args    []argument
	options []option
	subs    []*command
	run     func(*call) error
	parent  *command
	trailer string
}

type call struct {
	*session
	args    []string
	options map[string]string
}

func (c *call) arg(index int) string {
	if index < len(c.args) {
		return c.args[index]
	}
	return ""
}

func (c *call) has(name string) bool {
	_, ok := c.options[name]
	return ok
}

func (c *command) path() string {
	if c.parent == nil {
		return c.name
	}
	return c.parent.path() + " " + c.name
}

func (c *command) link() *command {
	for _, sub := range c.subs {
		sub.parent = c
		sub.link()
	}
	return c
}

func (c *command) find(name string) *command {
	for _, sub := range c.subs {
		if sub.name == name {
			return sub
		}
	}
	return nil
}

func (c *command) option(name string) *option {
	for i := range c.options {
		if c.options[i].name == name {
			return &c.options[i]
		}
	}
	return nil
}

func (c *command) execute(s *session, argv []string) error {
	if len(c.subs) > 0 {
		return c.dispatch(s, argv)
	}
	invocation := &call{session: s, options: map[string]string{}}
	for i := 0; i < len(argv); i++ {
		word := argv[i]
		switch {
		case word == "--":
			invocation.args = append(invocation.args, argv[i+1:]...)
			i = len(argv)
		case word == "-h" || word == "--help":
			s.write(c.usage(s.width))
			return nil
		case strings.HasPrefix(word, "--") || (len(word) > 1 && word[0] == '-'):
			name, value, joined := strings.Cut(strings.TrimPrefix(word, "--"), "=")
			known := c.option(name)
			if known == nil || !strings.HasPrefix(word, "--") {
				return c.misuse(s, fmt.Sprintf("unknown option '%s'", strings.SplitN(word, "=", 2)[0]))
			}
			if known.value != "" && !joined {
				if i+1 >= len(argv) {
					return c.misuse(s, fmt.Sprintf("option '%s' argument missing", known.flags()))
				}
				i++
				value = argv[i]
			}
			invocation.options[name] = value
		default:
			invocation.args = append(invocation.args, word)
		}
	}
	for i, arg := range c.args {
		if !arg.optional && i >= len(invocation.args) {
			return c.misuse(s, fmt.Sprintf("missing required argument '%s'", arg.name))
		}
	}
	for _, known := range c.options {
		if invocation.has(known.name) {
			continue
		}
		if known.required {
			return c.misuse(s, fmt.Sprintf("required option '%s' not specified", known.flags()))
		}
		if known.fallback != "" {
			invocation.options[known.name] = known.fallback
		}
	}
	return c.run(invocation)
}

func (c *command) dispatch(s *session, argv []string) error {
	if len(argv) == 0 {
		s.fail(c.usage(s.width))
		return exitCode(1)
	}
	word := argv[0]
	switch {
	case word == "-h" || word == "--help":
		s.write(c.usage(s.width))
		return nil
	case c.parent == nil && (word == "-V" || word == "--version"):
		s.write(version() + "\n")
		return nil
	case word == "help":
		if len(argv) > 1 {
			if sub := c.find(argv[1]); sub != nil {
				s.write(sub.usage(s.width))
				return nil
			}
		}
		s.write(c.usage(s.width))
		return nil
	case strings.HasPrefix(word, "-"):
		return c.misuse(s, fmt.Sprintf("unknown option '%s'", word))
	}
	sub := c.find(word)
	if sub == nil {
		text := fmt.Sprintf("unknown command '%s'", word)
		if near := c.nearest(word); near != "" {
			text += "\n(Did you mean " + near + "?)"
		}
		return c.misuse(s, text)
	}
	return sub.execute(s, argv[1:])
}

func (c *command) misuse(s *session, text string) error {
	s.fail("error: " + text + "\n\n" + c.usage(s.width))
	return exitCode(1)
}

func (c *command) nearest(word string) string {
	var best []string
	limit := 3
	for _, sub := range c.subs {
		gap := distance(word, sub.name)
		longest := max(len(word), len(sub.name))
		if float64(longest-gap)/float64(longest) <= 0.4 || gap > limit {
			continue
		}
		if gap < limit {
			limit, best = gap, nil
		}
		best = append(best, sub.name)
	}
	slices.Sort(best)
	if len(best) > 1 {
		return "one of " + strings.Join(best, ", ")
	}
	return strings.Join(best, "")
}

func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		previous := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			current := row[j]
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			row[j] = min(row[j]+1, row[j-1]+1, previous+cost)
			previous = current
		}
	}
	return row[len(b)]
}

type helpRow struct{ term, text string }

func (c *command) signature() string {
	words := []string{c.name}
	if len(c.options) > 0 {
		words = append(words, "[options]")
	}
	for _, arg := range c.args {
		words = append(words, arg.term())
	}
	return strings.Join(words, " ")
}

func (c *command) usage(width int) string {
	var args, options, subs []helpRow
	line := c.path() + " [options]"
	documented := false
	for _, arg := range c.args {
		line += " " + arg.term()
		args = append(args, helpRow{arg.name, arg.help})
		documented = documented || arg.help != ""
	}
	if !documented {
		args = nil
	}
	if c.parent == nil {
		options = append(options, helpRow{"-V, --version", "output the version number"})
	}
	for _, known := range c.options {
		text := known.help
		if known.fallback != "" {
			text = strings.TrimSpace(fmt.Sprintf("%s (default: %q)", text, known.fallback))
		}
		options = append(options, helpRow{known.flags(), text})
	}
	options = append(options, helpRow{"-h, --help", "display help for command"})
	if len(c.subs) > 0 {
		line += " [command]"
		for _, sub := range c.subs {
			subs = append(subs, helpRow{sub.signature(), sub.help})
		}
		subs = append(subs, helpRow{"help [command]", "display help for command"})
	}
	column := 0
	for _, rows := range [][]helpRow{args, options, subs} {
		for _, row := range rows {
			column = max(column, len(row.term))
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Usage: %s\n\n%s\n", line, c.help)
	for _, group := range []struct {
		title string
		rows  []helpRow
	}{{"Arguments:", args}, {"Options:", options}, {"Commands:", subs}} {
		if len(group.rows) == 0 {
			continue
		}
		fmt.Fprintf(&out, "\n%s\n", group.title)
		for _, row := range group.rows {
			out.WriteString(helpLine(row, column, width))
		}
	}
	out.WriteString(c.trailer)
	return out.String()
}

func helpLine(row helpRow, column, width int) string {
	if row.text == "" {
		return "  " + row.term + "\n"
	}
	indent := column + 2
	room := width - 2 - indent
	lines := []string{row.text}
	if room >= 40 {
		lines = wrap(row.text, room-1)
	}
	var out strings.Builder
	for i, text := range lines {
		head := ""
		if i == 0 {
			head = row.term
		}
		out.WriteString(strings.TrimRight(fmt.Sprintf("  %-*s%s", indent, head, text), " ") + "\n")
	}
	return out.String()
}

func wrap(text string, limit int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		if line != "" && len(line)+1+len(word) > limit {
			lines = append(lines, line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += word
	}
	return append(lines, line)
}
