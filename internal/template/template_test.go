package template

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func data(t *testing.T, payload, subscriber string) Data {
	t.Helper()
	var p, s map[string]any
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		t.Fatal(err)
	}
	if subscriber != "" {
		if err := json.Unmarshal([]byte(subscriber), &s); err != nil {
			t.Fatal(err)
		}
	}
	return Data{Payload: p, Subscriber: s}
}

func render(t *testing.T, src string, d Data) string {
	t.Helper()
	tm, err := Parse(src)
	if err != nil {
		t.Fatalf("parse %q: %v", src, err)
	}
	out, err := tm.Render(d, 4096)
	if err != nil {
		t.Fatalf("render %q: %v", src, err)
	}
	return out
}

func TestRender(t *testing.T) {
	d := data(t, `{"name":"Rahim","order":{"id":42,"paid":true,"total":12.5},"items":[{"n":"tea"},{"n":"rice"}],"empty":[],"none":null,"zero":0,"subscriber":"from payload"}`,
		`{"external_id":"u1","first_name":"Karim","tier":"gold"}`)
	for _, c := range []struct{ src, want string }{
		{"plain text", "plain text"},
		{"Hi {{name}}", "Hi Rahim"},
		{"Hi {{ name }}", "Hi Rahim"},
		{"#{{order.id}} {{order.total}} {{order.paid}}", "#42 12.5 true"},
		{"{{payload.name}}", "Rahim"},
		{"{{subscriber.first_name}} ({{subscriber.external_id}})", "Karim (u1)"},
		{"{{payload.subscriber}}", "from payload"},
		{"{{missing}}|{{order.missing}}|{{none}}", "||"},
		{"{{#order.paid}}paid{{/order.paid}}{{^order.paid}}due{{/order.paid}}", "paid"},
		{"{{#missing}}x{{/missing}}{{^missing}}none{{/missing}}", "none"},
		{"{{#items}}[{{n}}]{{/items}}", "[tea][rice]"},
		{"{{#items}}{{name}}:{{n}} {{/items}}", "Rahim:tea Rahim:rice "},
		{"{{#empty}}x{{/empty}}{{^empty}}no items{{/empty}}", "no items"},
		{"{{#zero}}x{{/zero}}{{^zero}}zero{{/zero}}", "zero"},
		{"{{#order}}{{id}}{{/order}}", "42"},
		{"{{name | upper}} {{name | lower}}", "RAHIM rahim"},
		{`{{missing | default "friend"}}`, "friend"},
		{`{{name | default "friend" | upper}}`, "RAHIM"},
		{"{{#items}}{{.}}{{/items}}", ""}, // a map item has no text of its own
		{"{{subscriber.tier | upper}}", "GOLD"},
		{"a {{! a comment }}b", "a b"},
		{"{{items}}", ""}, // lists and objects print nothing
	} {
		if got := render(t, c.src, d); got != c.want {
			t.Errorf("%q = %q, want %q", c.src, got, c.want)
		}
	}
	if got := render(t, "{{#tags}}{{.}},{{/tags}}", data(t, `{"tags":["a","b"]}`, "")); got != "a,b," {
		t.Errorf("list of strings: %q", got)
	}
}

// Values are data: a value that looks like a tag is printed, never rendered.
func TestValuesAreNeverTemplateSource(t *testing.T) {
	d := data(t, `{"x":"{{subscriber.secret}}"}`, `{"secret":"s3cret"}`)
	if got := render(t, "{{x}}", d); got != "{{subscriber.secret}}" {
		t.Fatalf("got %q", got)
	}
}

func TestUsesSubscriber(t *testing.T) {
	for src, want := range map[string]bool{
		"Hi {{name}}":                               false,
		"Hi {{payload.subscriber}}":                 false,
		"Hi {{subscriber.first_name}}":              true,
		"{{#subscriber.vip}}VIP{{/subscriber.vip}}": true,
		"{{#items}}{{subscriber.x}}{{/items}}":      true,
	} {
		tm, err := Parse(src)
		if err != nil {
			t.Fatal(err)
		}
		if tm.UsesSubscriber() != want {
			t.Errorf("%q: UsesSubscriber %v", src, !want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	deep := strings.Repeat("{{#a}}", MaxDepth+1) + strings.Repeat("{{/a}}", MaxDepth+1)
	for _, src := range []string{
		"{{name", "{{}}", "{{#a}}x", "{{/a}}", "{{#a}}x{{/b}}", "{{a b}}", "{{a | shout}}",
		`{{a | default}}`, `{{a | default "x}}`, "{{a..b}}", "{{.a}}", "{{a.}}", "{{#.}}x{{/.}}",
		strings.Repeat("x", MaxSource+1), deep, "{{a\x00}}",
	} {
		if _, err := Parse(src); err == nil {
			t.Errorf("%q parsed", src[:min(len(src), 40)])
		}
	}
	if _, err := Parse(strings.Repeat("{{#a}}", MaxDepth) + strings.Repeat("{{/a}}", MaxDepth)); err != nil {
		t.Errorf("depth %d refused: %v", MaxDepth, err)
	}
}

func TestRenderLimits(t *testing.T) {
	tm, _ := Parse("{{#items}}{{#items}}xxxxxxxxxx{{/items}}{{/items}}")
	items := make([]any, MaxItems+1)
	for i := range items {
		items[i] = map[string]any{}
	}
	if _, err := tm.Render(Data{Payload: map[string]any{"items": items}}, 1<<20); !errors.Is(err, ErrLimit) {
		t.Fatalf("a list of %d items: %v", len(items), err)
	}
	items = items[:MaxItems]
	if _, err := tm.Render(Data{Payload: map[string]any{"items": items}}, 1000); !errors.Is(err, ErrLimit) {
		t.Fatalf("output over the limit: %v", err)
	}
	small, _ := Parse("{{a}}")
	if out, err := small.Render(Data{Payload: map[string]any{"a": strings.Repeat("y", 50)}}, 50); err != nil || len(out) != 50 {
		t.Fatalf("output at the limit: %d %v", len(out), err)
	}
}

func FuzzParseRender(f *testing.F) {
	for _, s := range []string{"Hi {{name}}", "{{#a}}{{b | upper}}{{/a}}", "{{^x}}y{{/x}}", `{{a | default "z"}}`, "{{! c }}"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		tm, err := Parse(src)
		if err != nil {
			return
		}
		out, err := tm.Render(Data{Payload: map[string]any{"a": []any{map[string]any{"b": "c"}, "d"}, "name": "n", "x": true}}, 2000)
		if err == nil && len(out) > 2000 {
			t.Fatalf("output of %d bytes over the 2,000 limit", len(out))
		}
	})
}

// Empty sections still cost their items: three nested sections over 100 items must not
// run a million iterations for free.
func TestEveryItemCostsAStep(t *testing.T) {
	tm, err := Parse("{{#a}}{{#a}}{{#a}}{{/a}}{{/a}}{{/a}}x")
	if err != nil {
		t.Fatal(err)
	}
	items := make([]any, MaxItems)
	for i := range items {
		items[i] = true
	}
	b := NewBudget(MaxSteps)
	if _, err := tm.RenderBudget(Data{Payload: map[string]any{"a": items}}, 1000, b); !errors.Is(err, ErrLimit) {
		t.Fatalf("1M iterations of empty sections: %v", err)
	}
}

// One budget is shared by every render it is given to.
func TestBudgetIsShared(t *testing.T) {
	tm, _ := Parse("{{#a}}x{{/a}}")
	items := make([]any, MaxItems)
	for i := range items {
		items[i] = true
	}
	b := NewBudget(450) // each render costs 201: the section, 100 items and 100 texts
	d := Data{Payload: map[string]any{"a": items}}
	if _, err := tm.RenderBudget(d, 1000, b); err != nil {
		t.Fatal(err)
	}
	if _, err := tm.RenderBudget(d, 1000, b); err != nil {
		t.Fatal(err)
	}
	if _, err := tm.RenderBudget(d, 1000, b); !errors.Is(err, ErrLimit) {
		t.Fatalf("a third render past a shared budget of 450: %v", err)
	}
}

// Filters cost in proportion to the text they change.
func TestFiltersCostTheirText(t *testing.T) {
	src := "{{a" + strings.Repeat(" | upper | lower", 200) + "}}"
	tm, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tm.RenderBudget(Data{Payload: map[string]any{"a": strings.Repeat("q", 3400)}}, 4000, NewBudget(MaxSteps)); !errors.Is(err, ErrLimit) {
		t.Fatalf("400 filters over 3,400 bytes: %v", err)
	}
}
