package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	TypeText       = "text"
	TypeSecret     = "secret"
	TypeInt        = "int"
	TypeBool       = "bool"
	TypeChoice     = "choice"
	TypeTags       = "tags"
	TypeSearch     = "search"
	TypeFolder     = "folder"
	TypeGallery    = "gallery"
	TypeCollection = "collection"
)

var settingTypes = []string{TypeText, TypeSecret, TypeInt, TypeBool, TypeChoice, TypeTags, TypeSearch, TypeFolder, TypeGallery, TypeCollection}

// MaxValue is the longest text a setting holds.
const MaxValue = 4096

// A Setting's Default is of its type: an int64, a bool, a []string for
// tags, a string for the others; nil when the manifest gives none.
type Setting struct {
	Key      string   `json:"-"`
	Type     string   `json:"type"`
	Label    string   `json:"label"`
	Hint     string   `json:"hint,omitempty"`
	Default  any      `json:"default,omitempty"`
	Min      *int64   `json:"min,omitempty"`
	Max      *int64   `json:"max,omitempty"`
	Pattern  string   `json:"pattern,omitempty"`
	Choices  []string `json:"choices,omitempty"`
	Required bool     `json:"required,omitempty"`
}

// Settings keeps the file's order, which the form follows.
type Settings []Setting

func (s Settings) Find(key string) (Setting, bool) {
	i := slices.IndexFunc(s, func(v Setting) bool { return v.Key == key })
	if i < 0 {
		return Setting{}, false
	}
	return s[i], true
}

func (s Settings) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, v := range s {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := json.Marshal(v.Key)
		if err != nil {
			return nil, err
		}
		body, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(body)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

type rawSetting struct {
	key      string
	Type     string   `toml:"type" json:"type"`
	Label    string   `toml:"label" json:"label"`
	Hint     string   `toml:"hint" json:"hint"`
	Default  any      `toml:"default" json:"default"`
	Min      *int64   `toml:"min" json:"min"`
	Max      *int64   `toml:"max" json:"max"`
	Pattern  string   `toml:"pattern" json:"pattern"`
	Choices  []string `toml:"choices" json:"choices"`
	Required bool     `toml:"required" json:"required"`
}

type rawSettings []rawSetting

func (s *rawSettings) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	open, err := dec.Token()
	if err != nil {
		return err
	}
	if open == nil {
		return nil
	}
	if open != json.Delim('{') {
		return errors.New("settings is an object")
	}
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		var v rawSetting
		if err := dec.Decode(&v); err != nil {
			return err
		}
		v.key, _ = key.(string)
		if seen[v.key] {
			return fmt.Errorf("setting %q is there twice", v.key)
		}
		seen[v.key] = true
		*s = append(*s, v)
	}
	return nil
}

func (raw rawSetting) read(r *Report) Setting {
	s := Setting{Key: raw.key, Type: raw.Type, Label: strings.TrimSpace(raw.Label), Hint: strings.TrimSpace(raw.Hint),
		Min: raw.Min, Max: raw.Max, Pattern: raw.Pattern, Choices: raw.Choices, Required: raw.Required}
	if err := s.check(); err != nil {
		r.refuse("setting %s: %v", raw.key, err)
		return s
	}
	if raw.Default != nil {
		unhinted := s
		unhinted.Hint = ""
		v, err := unhinted.Value(raw.Default)
		if err != nil {
			r.refuse("setting %s: default: %v", raw.key, err)
		}
		s.Default = v
	}
	return s
}

func (s Setting) check() error {
	n := utf8.RuneCountInString(s.Label)
	switch {
	case !keyRe.MatchString(s.Key):
		return errors.New("the name must match [a-z][a-z0-9_]{0,31}")
	case !slices.Contains(settingTypes, s.Type):
		return fmt.Errorf("unknown type %q", s.Type)
	case n == 0 || n > MaxLabel:
		return fmt.Errorf("label must be 1-%d characters", MaxLabel)
	case utf8.RuneCountInString(s.Hint) > MaxHint:
		return fmt.Errorf("hint is %d characters at most", MaxHint)
	case (s.Min != nil || s.Max != nil) && s.Type != TypeInt:
		return errors.New("min and max are an int's")
	case s.Min != nil && s.Max != nil && *s.Min > *s.Max:
		return errors.New("min is above max")
	case s.Pattern != "" && s.Type != TypeText:
		return errors.New("a pattern is a text's")
	case len(s.Pattern) > MaxPattern:
		return fmt.Errorf("pattern is %d characters at most", MaxPattern)
	case len(s.Choices) > 0 && s.Type != TypeChoice:
		return errors.New("choices are a choice's")
	case s.Type == TypeChoice && (len(s.Choices) == 0 || len(s.Choices) > MaxChoices || slices.Contains(s.Choices, "")):
		return fmt.Errorf("a choice has 1 to %d choices", MaxChoices)
	}
	if _, err := regexp.Compile(s.Pattern); err != nil {
		return fmt.Errorf("pattern: %v", err)
	}
	return nil
}

// Value is v as the setting keeps it, or why it cannot be. An empty text
// passes whatever Required says: whether a value is missing is the form's
// to tell.
func (s Setting) Value(v any) (any, error) {
	switch s.Type {
	case TypeInt:
		n, ok := v.(int64)
		if f, isFloat := v.(float64); isFloat {
			n, ok = int64(f), f == math.Trunc(f) && math.Abs(f) <= 1<<53
		}
		switch {
		case !ok:
			return nil, errors.New("it takes a whole number")
		case s.Min != nil && n < *s.Min:
			return nil, fmt.Errorf("%d at least", *s.Min)
		case s.Max != nil && n > *s.Max:
			return nil, fmt.Errorf("%d at most", *s.Max)
		}
		return n, nil
	case TypeBool:
		b, ok := v.(bool)
		if !ok {
			return nil, errors.New("it takes true or false")
		}
		return b, nil
	case TypeTags:
		tags, ok := v.([]string)
		if list, isList := v.([]any); isList {
			ok = true
			for _, e := range list {
				tag, isText := e.(string)
				ok = ok && isText
				tags = append(tags, tag)
			}
		}
		if !ok || slices.Contains(tags, "") || len(strings.Join(tags, " ")) > MaxValue {
			return nil, errors.New("it takes a list of tags")
		}
		return append([]string{}, tags...), nil
	}
	text, ok := v.(string)
	switch {
	case !ok:
		return nil, errors.New("it takes a text")
	case len(text) > MaxValue:
		return nil, fmt.Errorf("%d characters at most", MaxValue)
	case text == "":
		return text, nil
	case s.Type == TypeChoice && !slices.Contains(s.Choices, text):
		return nil, fmt.Errorf("one of %s", strings.Join(s.Choices, ", "))
	}
	if s.Pattern != "" {
		if ok, err := regexp.MatchString(s.Pattern, text); err != nil || !ok {
			if s.Hint != "" {
				return nil, errors.New("it does not fit what the hint asks")
			}
			return nil, errors.New("it must match " + s.Pattern)
		}
	}
	return text, nil
}
