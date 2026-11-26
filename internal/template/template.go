// Package template is Rezify's logic-less template engine (spec 9.7): variables,
// sections, inverted sections and a few filters. It runs no code, reads no files and
// makes no calls, and every render is bounded. Values are data: a value that looks like
// a tag is printed as it is, never rendered.
//
//	Hi {{subscriber.first_name | default "there"}}, order #{{order.id}} is {{#paid}}paid{{/paid}}{{^paid}}due{{/paid}}.
//	{{#items}}- {{name}}{{/items}}
//
// A bare name ({{order.id}}) reads the trigger payload, as does {{payload.…}};
// {{subscriber.…}} reads the subscriber's attributes and external_id. Inside a section,
// names are looked up in the section's item first.
package template

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Limits on a template and on one render.
const (
	MaxSource = 8 * 1024 // bytes of template source
	MaxDepth  = 8        // nested sections
	MaxItems  = 100      // items of one list a section walks
	// MaxSteps is the work one message may take: a node, a section item, and every 64
	// bytes a filter changes each cost a step.
	MaxSteps = 20_000
)

// ErrLimit is returned when a render would exceed a limit.
var ErrLimit = errors.New("template: render limit exceeded")

// Data is what a template reads.
type Data struct {
	Payload    map[string]any // the trigger's payload, decoded from JSON
	Subscriber map[string]any // attributes plus external_id; nil when the template does not use it
}

// Template is a parsed template.
type Template struct {
	nodes      []node
	subscriber bool
}

type kind int

const (
	text kind = iota
	variable
	section
	inverted
)

type node struct {
	kind     kind
	text     string   // text
	path     []string // variable, section; ["."] is the current item
	filters  []filter
	children []node
}

type filter struct {
	name string
	arg  string
}

// Parse checks and compiles src.
func Parse(src string) (*Template, error) {
	if len(src) > MaxSource {
		return nil, fmt.Errorf("template: longer than %d bytes", MaxSource)
	}
	if strings.ContainsRune(src, 0) {
		return nil, errors.New("template: contains a NUL byte")
	}
	t := &Template{}
	type frame struct {
		n    node
		name string
	}
	stack := []frame{{}}
	rest := src
	for rest != "" {
		i := strings.Index(rest, "{{")
		if i < 0 {
			stack[len(stack)-1].n.children = append(stack[len(stack)-1].n.children, node{kind: text, text: rest})
			break
		}
		if i > 0 {
			stack[len(stack)-1].n.children = append(stack[len(stack)-1].n.children, node{kind: text, text: rest[:i]})
		}
		rest = rest[i+2:]
		j := strings.Index(rest, "}}")
		if j < 0 {
			return nil, errors.New("template: a tag is not closed with }}")
		}
		tag := strings.TrimSpace(rest[:j])
		rest = rest[j+2:]
		if tag == "" {
			return nil, errors.New("template: empty tag")
		}
		switch tag[0] {
		case '!':
			continue
		case '#', '^':
			name := strings.TrimSpace(tag[1:])
			path, err := parsePath(name)
			if err != nil {
				return nil, err
			}
			if name == "." {
				return nil, errors.New("template: a section needs a name")
			}
			if len(stack) > MaxDepth {
				return nil, fmt.Errorf("template: sections nested deeper than %d", MaxDepth)
			}
			k := section
			if tag[0] == '^' {
				k = inverted
			}
			t.note(path)
			stack = append(stack, frame{n: node{kind: k, path: path}, name: name})
		case '/':
			name := strings.TrimSpace(tag[1:])
			if len(stack) == 1 || stack[len(stack)-1].name != name {
				return nil, fmt.Errorf("template: {{/%s}} does not close the open section", name)
			}
			done := stack[len(stack)-1].n
			stack = stack[:len(stack)-1]
			stack[len(stack)-1].n.children = append(stack[len(stack)-1].n.children, done)
		default:
			n, err := parseVariable(tag)
			if err != nil {
				return nil, err
			}
			t.note(n.path)
			stack[len(stack)-1].n.children = append(stack[len(stack)-1].n.children, n)
		}
	}
	if len(stack) != 1 {
		return nil, fmt.Errorf("template: section %q is not closed", stack[len(stack)-1].name)
	}
	t.nodes = stack[0].n.children
	return t, nil
}

func (t *Template) note(path []string) {
	if path[0] == "subscriber" {
		t.subscriber = true
	}
}

// UsesSubscriber reports whether the template reads the subscriber, so it must be
// rendered once per subscriber rather than once per locale.
func (t *Template) UsesSubscriber() bool { return t.subscriber }

func parsePath(s string) ([]string, error) {
	if s == "." {
		return []string{"."}, nil
	}
	parts := strings.Split(s, ".")
	for _, p := range parts {
		if p == "" {
			return nil, fmt.Errorf("template: %q is not a name", s)
		}
		for _, r := range p {
			if !nameRune(r) {
				return nil, fmt.Errorf("template: %q is not a name", s)
			}
		}
	}
	return parts, nil
}

func nameRune(r rune) bool {
	return r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

// parseVariable reads `path [| filter ["arg"]]...`.
func parseVariable(tag string) (node, error) {
	segs, err := splitFilters(tag)
	if err != nil {
		return node{}, err
	}
	path, err := parsePath(segs[0])
	if err != nil {
		return node{}, err
	}
	n := node{kind: variable, path: path}
	for _, s := range segs[1:] {
		name, arg, hasArg := strings.Cut(s, " ")
		arg = strings.TrimSpace(arg)
		switch {
		case (name == "upper" || name == "lower") && !hasArg:
			n.filters = append(n.filters, filter{name: name})
		case name == "default" && hasArg && len(arg) >= 2 && arg[0] == '"' && arg[len(arg)-1] == '"':
			v, err := strconv.Unquote(arg)
			if err != nil {
				return node{}, fmt.Errorf("template: bad default %s", arg)
			}
			n.filters = append(n.filters, filter{name: name, arg: v})
		default:
			return node{}, fmt.Errorf("template: unknown filter %q (upper, lower, default \"text\")", s)
		}
	}
	return n, nil
}

// splitFilters splits on | outside double quotes and trims each part.
func splitFilters(tag string) ([]string, error) {
	var parts []string
	var cur strings.Builder
	quoted := false
	for i := 0; i < len(tag); i++ {
		c := tag[i]
		switch {
		case c == '\\' && quoted && i+1 < len(tag):
			cur.WriteByte(c)
			i++
			cur.WriteByte(tag[i])
			continue
		case c == '"':
			quoted = !quoted
		case c == '|' && !quoted:
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	if quoted {
		return nil, errors.New("template: unterminated quote")
	}
	parts = append(parts, strings.TrimSpace(cur.String()))
	for _, p := range parts {
		if p == "" {
			return nil, errors.New("template: empty name or filter")
		}
	}
	return parts, nil
}

// Budget is the work several renders share: every field of one message, or every
// locale of a notification. Not safe for concurrent use.
type Budget struct{ left int }

// NewBudget allows steps of work.
func NewBudget(steps int) *Budget { return &Budget{left: steps} }

func (b *Budget) spend(n int) error {
	b.left -= n
	if b.left < 0 {
		return ErrLimit
	}
	return nil
}

type renderer struct {
	d      Data
	stack  []any
	out    strings.Builder
	max    int
	budget *Budget
}

// Render executes the template with a budget of its own. The output is at most
// maxBytes long.
func (t *Template) Render(d Data, maxBytes int) (string, error) {
	return t.RenderBudget(d, maxBytes, NewBudget(MaxSteps))
}

// RenderBudget executes the template, spending from b.
func (t *Template) RenderBudget(d Data, maxBytes int, b *Budget) (string, error) {
	r := &renderer{d: d, max: maxBytes, budget: b}
	if err := r.walk(t.nodes); err != nil {
		return "", err
	}
	return r.out.String(), nil
}

func (r *renderer) write(s string) error {
	if r.out.Len()+len(s) > r.max {
		return ErrLimit
	}
	r.out.WriteString(s)
	return nil
}

func (r *renderer) walk(nodes []node) error {
	for _, n := range nodes {
		if err := r.budget.spend(1); err != nil {
			return err
		}
		switch n.kind {
		case text:
			if err := r.write(n.text); err != nil {
				return err
			}
		case variable:
			s := scalar(r.lookup(n.path))
			for _, f := range n.filters {
				if err := r.budget.spend(1 + len(s)/64); err != nil {
					return err
				}
				switch f.name {
				case "upper":
					s = strings.ToUpper(s)
				case "lower":
					s = strings.ToLower(s)
				case "default":
					if s == "" {
						s = f.arg
					}
				}
			}
			if err := r.write(s); err != nil {
				return err
			}
		case section, inverted:
			v := r.lookup(n.path)
			if n.kind == inverted {
				if !truthy(v) {
					if err := r.walk(n.children); err != nil {
						return err
					}
				}
				continue
			}
			if !truthy(v) {
				continue
			}
			items, isList := v.([]any)
			if !isList {
				items = []any{v}
			}
			if len(items) > MaxItems {
				return ErrLimit
			}
			for _, it := range items {
				if err := r.budget.spend(1); err != nil {
					return err
				}
				r.stack = append(r.stack, it)
				err := r.walk(n.children)
				r.stack = r.stack[:len(r.stack)-1]
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (r *renderer) lookup(path []string) any {
	if path[0] == "." {
		if len(r.stack) == 0 {
			return nil
		}
		return r.stack[len(r.stack)-1]
	}
	for i := len(r.stack) - 1; i >= 0; i-- {
		if m, ok := r.stack[i].(map[string]any); ok {
			if v, ok := m[path[0]]; ok {
				return walk(v, path[1:])
			}
		}
	}
	switch path[0] {
	case "subscriber":
		return walk(r.d.Subscriber, path[1:])
	case "payload":
		return walk(r.d.Payload, path[1:])
	}
	return walk(r.d.Payload, path)
}

func walk(v any, path []string) any {
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	if m, ok := v.(map[string]any); ok && m == nil {
		return nil
	}
	return v
}

// scalar prints strings, numbers and booleans; lists, objects and null print nothing.
func scalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	}
	return ""
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}
