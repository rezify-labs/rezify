package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/rezify-labs/rezify/internal/template"
)

// MaxVariantBytes bounds one resolved message (title, body, data and image as JSON):
// providers cap payloads at about 4 KB, and the rest is left for their envelope.
const MaxVariantBytes = 3500

// ErrRender is returned for a template that does not render to a sendable message.
var ErrRender = errors.New("pipeline: the template does not render to a valid message")

// Renderer renders templated content. Templates are parsed and the payload decoded
// once, so a provider worker builds one per job and renders each subscriber with it.
type Renderer struct {
	c       Content
	payload map[string]any
	parsed  map[string]*template.Template // by source text
}

// NewRenderer prepares c. Content that is not templated is returned as it is.
func NewRenderer(c Content) (*Renderer, error) {
	r := &Renderer{c: c, parsed: map[string]*template.Template{}}
	if !c.Templated {
		return r, nil
	}
	if len(c.Payload) > 0 {
		if err := json.Unmarshal(c.Payload, &r.payload); err != nil {
			return nil, fmt.Errorf("%w: payload: %w", ErrRender, err)
		}
	}
	srcs := []string{c.Title, c.Body, c.ImageURL}
	for _, v := range c.Data {
		srcs = append(srcs, v)
	}
	for _, v := range c.Localized {
		srcs = append(srcs, v.Title, v.Body, v.ImageURL)
	}
	for _, s := range srcs {
		if _, ok := r.parsed[s]; ok {
			continue
		}
		t, err := template.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrRender, err)
		}
		r.parsed[s] = t
	}
	return r, nil
}

// Message resolves the message for key (Content.MessageKey) and renders it for one
// subscriber: their attributes plus external_id, or nil.
// Every field of the message shares one budget of template.MaxSteps.
func (r *Renderer) Message(key string, subscriber map[string]any) (Message, error) {
	m := r.c.For(key)
	if !r.c.Templated {
		return m, nil
	}
	d := template.Data{Payload: r.payload, Subscriber: subscriber}
	budget := template.NewBudget(template.MaxSteps)
	field := func(s string) (string, error) {
		out, err := r.parsed[s].RenderBudget(d, MaxVariantBytes, budget)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrRender, err)
		}
		return out, nil
	}
	var err error
	if m.Title, err = field(m.Title); err != nil {
		return Message{}, err
	}
	if m.Body, err = field(m.Body); err != nil {
		return Message{}, err
	}
	if m.ImageURL, err = field(m.ImageURL); err != nil {
		return Message{}, err
	}
	if len(m.Data) > 0 {
		data := make(map[string]string, len(m.Data))
		for k, v := range m.Data {
			if data[k], err = field(v); err != nil {
				return Message{}, err
			}
		}
		m.Data = data
	}
	if err := checkMessage(m); err != nil {
		return Message{}, err
	}
	return m, nil
}

// checkMessage applies to a rendered message the rules inline content is checked by.
func checkMessage(m Message) error {
	if m.Title == "" && m.Body == "" {
		return fmt.Errorf("%w: it renders without a title or a body", ErrRender)
	}
	if strings.ContainsRune(m.Title+m.Body+m.ImageURL, 0) {
		return fmt.Errorf("%w: NUL character", ErrRender)
	}
	if m.ImageURL != "" {
		u, err := url.Parse(m.ImageURL)
		if err != nil || len(m.ImageURL) > 1024 || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return fmt.Errorf("%w: the image is not an https URL", ErrRender)
		}
	}
	b, _ := json.Marshal(m)
	if len(b) > MaxVariantBytes {
		return fmt.Errorf("%w: larger than 3.5 KB", ErrRender)
	}
	return nil
}

// acceptSteps bounds the work of rendering every locale of one notification in the API.
const acceptSteps = 5 * template.MaxSteps

// RenderContent renders a template that does not read the subscriber into plain
// content: once per locale, when the notification is accepted. Every field of every
// locale shares one budget, and each locale's message is checked as inline content is.
func RenderContent(c Content) (Content, error) {
	r, err := NewRenderer(c)
	if err != nil {
		return Content{}, err
	}
	out := c
	out.Templated, out.Payload = false, nil
	d := template.Data{Payload: r.payload}
	budget := template.NewBudget(acceptSteps)
	field := func(src string) (string, error) {
		if src == "" {
			return "", nil
		}
		s, err := r.parsed[src].RenderBudget(d, MaxVariantBytes, budget)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrRender, err)
		}
		return s, nil
	}
	for _, f := range []*string{&out.Title, &out.Body, &out.ImageURL} {
		if *f, err = field(*f); err != nil {
			return Content{}, err
		}
	}
	if len(c.Data) > 0 {
		out.Data = make(map[string]string, len(c.Data))
		for k, v := range c.Data {
			if out.Data[k], err = field(v); err != nil {
				return Content{}, err
			}
		}
	}
	if err := checkMessage(out.For("")); err != nil {
		return Content{}, err
	}
	if len(c.Localized) > 0 {
		out.Localized = make(map[string]Variant, len(c.Localized))
		for loc, v := range c.Localized {
			var rv Variant
			for _, f := range []struct {
				src string
				dst *string
			}{{v.Title, &rv.Title}, {v.Body, &rv.Body}, {v.ImageURL, &rv.ImageURL}} {
				if *f.dst, err = field(f.src); err != nil {
					return Content{}, err
				}
			}
			out.Localized[loc] = rv
			if err := checkMessage(out.For(loc)); err != nil {
				return Content{}, err
			}
		}
	}
	return out, nil
}
