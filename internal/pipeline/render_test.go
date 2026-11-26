package pipeline

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rezify-labs/rezify/internal/template"
)

func templated() Content {
	return Content{
		Title: "Hi {{subscriber.first_name | default \"there\"}}", Body: "Order #{{order.id}}",
		Data:      map[string]string{"order": "{{order.id}}", "static": "x"},
		ImageURL:  "https://img.example.com/{{order.id}}.png",
		Localized: map[string]Variant{"bn": {Title: "হ্যালো {{subscriber.first_name}}"}},
		Templated: true, Payload: json.RawMessage(`{"order":{"id":7}}`),
	}
}

func TestRendererPerSubscriber(t *testing.T) {
	c := templated()
	r, err := NewRenderer(c)
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Message(c.MessageKey("en"), map[string]any{"first_name": "Karim"})
	if err != nil {
		t.Fatal(err)
	}
	want := Message{Title: "Hi Karim", Body: "Order #7", Data: map[string]string{"order": "7", "static": "x"}, ImageURL: "https://img.example.com/7.png"}
	if m.Title != want.Title || m.Body != want.Body || m.ImageURL != want.ImageURL || m.Data["order"] != "7" || m.Data["static"] != "x" {
		t.Fatalf("got %+v, want %+v", m, want)
	}
	bn, err := r.Message(c.MessageKey("bn-BD"), map[string]any{"first_name": "করিম"})
	if err != nil || bn.Title != "হ্যালো করিম" || bn.Body != "Order #7" {
		t.Fatalf("bn: %+v %v", bn, err)
	}
	anon, _ := r.Message("", nil)
	if anon.Title != "Hi there" {
		t.Fatalf("no subscriber: %q", anon.Title)
	}
}

// Content that is not templated passes through unchanged, tags and all.
func TestRendererLeavesPlainContent(t *testing.T) {
	c := Content{Title: "{{not a tag}}", Body: "b"}
	r, err := NewRenderer(c)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := r.Message("", map[string]any{"x": 1})
	if m.Title != "{{not a tag}}" {
		t.Fatalf("plain content was rendered: %q", m.Title)
	}
}

func TestRenderedMessageLimits(t *testing.T) {
	c := templated()
	c.Body = "{{big}}"
	c.Payload = json.RawMessage(`{"big":"` + strings.Repeat("x", 4000) + `"}`)
	r, err := NewRenderer(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Message("", nil); !errors.Is(err, ErrRender) {
		t.Fatalf("a 4,000-byte body: %v", err)
	}
	// A rendered image must still be an https URL.
	c = templated()
	c.ImageURL = "{{u}}"
	c.Payload = json.RawMessage(`{"u":"http://example.com/a.png"}`)
	r, _ = NewRenderer(c)
	if _, err := r.Message("", nil); !errors.Is(err, ErrRender) {
		t.Fatalf("an http image: %v", err)
	}
}

func TestRenderContentWithoutSubscriber(t *testing.T) {
	c := templated()
	c.Title = "Hi {{name}}"
	c.Localized = map[string]Variant{"bn": {Title: "হ্যালো {{name}}"}}
	c.Payload = json.RawMessage(`{"name":"Rahim","order":{"id":9}}`)
	out, err := RenderContent(c)
	if err != nil {
		t.Fatal(err)
	}
	if out.Templated || out.Title != "Hi Rahim" || out.Body != "Order #9" || out.Localized["bn"].Title != "হ্যালো Rahim" ||
		out.Data["order"] != "9" || out.ImageURL != "https://img.example.com/9.png" || out.Payload != nil {
		t.Fatalf("got %+v", out)
	}
	if _, err := template.Parse(out.Title); err != nil {
		t.Fatal(err)
	}
}

// Each field may be under the limit while the message as a whole is over it.
func TestRenderedMessageAsAWholeIsLimited(t *testing.T) {
	c := Content{Title: "{{a}}", Body: "{{a}}", Templated: true, Payload: json.RawMessage(`{"a":"` + strings.Repeat("z", 2000) + `"}`)}
	r, err := NewRenderer(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Message("", nil); !errors.Is(err, ErrRender) {
		t.Fatalf("a 4,000-byte message of two 2,000-byte fields: %v", err)
	}
}

// Every locale of a notification shares one budget at accept time.
func TestRenderContentSharesOneBudget(t *testing.T) {
	heavy := "{{#a}}{{#a}}{{/a}}{{/a}}x" // about 10,200 steps with 100 items; the budget is 100,000
	c := Content{Title: heavy, Templated: true, Localized: map[string]Variant{}}
	for _, loc := range []string{"bn", "en", "fr", "de", "es", "it", "nl", "pt", "ru", "ar", "hi"} {
		c.Localized[loc] = Variant{Title: heavy}
	}
	items := make([]any, 100)
	for i := range items {
		items[i] = true
	}
	p, _ := json.Marshal(map[string]any{"a": items})
	c.Payload = p
	if _, err := RenderContent(c); !errors.Is(err, ErrRender) {
		t.Fatalf("12 variants of 10,200 steps each: %v", err)
	}
	c.Localized = map[string]Variant{"bn": {Title: heavy}}
	if _, err := RenderContent(c); err != nil {
		t.Fatalf("2 variants of 10,200 steps: %v", err)
	}
}
