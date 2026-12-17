package settings

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Normalize checks a value for a setting and returns it in canonical form:
// numbers as Go prints them, booleans as on/off, choices as listed.
func (d *Def) Normalize(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", fmt.Errorf("%s needs a value", d.Key)
	}
	switch d.Kind {
	case Int:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return "", fmt.Errorf("%s takes a whole number, not %q", d.Key, raw)
		}
		if err := d.inRange(float64(n)); err != nil {
			return "", err
		}
		return strconv.FormatInt(n, 10), nil
	case Float:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return "", fmt.Errorf("%s takes a number, not %q", d.Key, raw)
		}
		if err := d.inRange(f); err != nil {
			return "", err
		}
		return strconv.FormatFloat(f, 'g', -1, 64), nil
	case Bool:
		switch strings.ToLower(v) {
		case "on", "true", "yes", "1", "enabled":
			return "on", nil
		case "off", "false", "no", "0", "disabled":
			return "off", nil
		}
		return "", fmt.Errorf("%s is on or off, not %q", d.Key, raw)
	case Enum:
		lower := strings.ToLower(v)
		if slices.Contains(d.Choices, lower) {
			return lower, nil
		}
		return "", fmt.Errorf("%s is one of %s, not %q", d.Key, strings.Join(d.Choices, ", "), raw)
	case Text:
		return d.normalizeText(v, raw)
	}
	return "", fmt.Errorf("%s has an unknown kind", d.Key)
}

func (d *Def) normalizeText(v, raw string) (string, error) {
	if len(v) > 4096 {
		return "", fmt.Errorf("%s is too long", d.Key)
	}
	if strings.ContainsAny(v, "\x00\n\r") {
		return "", fmt.Errorf("%s must be a single line", d.Key)
	}
	switch {
	case d.Pattern != nil:
		if !d.Pattern.MatchString(v) {
			return "", fmt.Errorf("%s takes %s, not %q", d.Key, d.PatternHelp, raw)
		}
	case d.JSON:
		var obj map[string]any
		if err := json.Unmarshal([]byte(v), &obj); err != nil || obj == nil {
			return "", fmt.Errorf("%s takes a JSON object, like {\"enable_thinking\":false}", d.Key)
		}
		canon, _ := json.Marshal(obj)
		return string(canon), nil
	case d.Duration:
		if _, err := ParseKeepAlive(v); err != nil {
			return "", fmt.Errorf("%s %w", d.Key, err)
		}
		return strings.ToLower(v), nil
	case d.Key == "extra-args":
		if _, err := ExtraArgs(v); err != nil {
			return "", err
		}
	}
	return v, nil
}

func (d *Def) inRange(f float64) error {
	if d.Min != nil && f < *d.Min || d.Max != nil && f > *d.Max {
		return fmt.Errorf("%s must be between %s and %s", d.Key, fmtNum(d.Min), fmtNum(d.Max))
	}
	return nil
}

func fmtNum(f *float64) string {
	if f == nil {
		return "∞"
	}
	return strconv.FormatFloat(*f, 'g', -1, 64)
}

// ParseKeepAlive reads a keep-alive: a duration like 10m, or forever (also
// -1) to stay loaded until alpaca stops. Zero unloads a model as soon as its
// reply is done.
func ParseKeepAlive(v string) (time.Duration, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "forever", "-1", "never":
		return -1, nil
	case "0":
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("takes a duration like 10m, or forever")
	}
	if d < 0 {
		return -1, nil
	}
	return d, nil
}

// ParseAssignment splits "key=value" and checks it. It is how --set reads
// its argument.
func ParseAssignment(s string) (key, value string, err error) {
	k, v, ok := strings.Cut(s, "=")
	if !ok {
		return "", "", fmt.Errorf("%q is not key=value", s)
	}
	d, ok := Lookup(k)
	if !ok {
		return "", "", UnknownError(k)
	}
	v, err = d.Normalize(v)
	if err != nil {
		return "", "", err
	}
	return d.Key, v, nil
}

// UnknownError names a key that is not a setting, suggesting a near one.
func UnknownError(key string) error {
	k := normalizeKey(key)
	best, bestScore := "", 0
	for _, d := range Defs {
		if s := similarity(k, d.Key); s > bestScore {
			best, bestScore = d.Key, s
		}
	}
	if bestScore >= 3 {
		return fmt.Errorf("no setting called %q — did you mean %s? (alpaca config lists them all)", key, best)
	}
	return fmt.Errorf("no setting called %q (alpaca config lists them all)", key)
}

// similarity is the length of the longest common substring.
func similarity(a, b string) int {
	best := 0
	for i := range a {
		for j := range b {
			n := 0
			for i+n < len(a) && j+n < len(b) && a[i+n] == b[j+n] {
				n++
			}
			best = max(best, n)
		}
	}
	return best
}

// --- layers -------------------------------------------------------------------

// Source is where a setting's value came from.
type Source string

const (
	FromDefault Source = "default"
	// FromModelFile is a value the model's publisher recommends, read from
	// its GGUF header or Modelfile.
	FromModelFile Source = "model file"
	FromGlobal    Source = "all models"
	FromModel     Source = "this model"
	FromSession   Source = "this session"
)

// Value is a setting resolved for one model.
type Value struct {
	Def    *Def
	Value  string
	Source Source
}

// Set reports whether anything set the value.
func (v Value) Set() bool { return v.Source != FromDefault }

// Resolve works out every setting for a model: the session's value if it has
// one, then the model's, then the all-models one. recommended holds the
// model publisher's own values, used when nothing else is set.
func Resolve(f *File, model string, session, recommended map[string]string) []Value {
	var global, mine map[string]string
	if f != nil {
		global = f.Global
		mine = f.Models[model]
	}
	out := make([]Value, 0, len(Defs))
	for _, d := range Defs {
		v := Value{Def: d, Source: FromDefault}
		switch {
		case session[d.Key] != "":
			v.Value, v.Source = session[d.Key], FromSession
		case mine[d.Key] != "":
			v.Value, v.Source = mine[d.Key], FromModel
		case global[d.Key] != "":
			v.Value, v.Source = global[d.Key], FromGlobal
		case recommended[d.Key] != "":
			v.Value, v.Source = recommended[d.Key], FromModelFile
		}
		out = append(out, v)
	}
	return out
}

// Get finds one resolved value.
func Get(vals []Value, key string) (Value, bool) {
	for _, v := range vals {
		if v.Def.Key == key {
			return v, v.Set()
		}
	}
	return Value{}, false
}

// --- the view the API serves ------------------------------------------------------

// Entry is one setting as a client shows it.
type Entry struct {
	Key     string   `json:"key"`
	Group   string   `json:"group"`
	Kind    Kind     `json:"kind"`
	Scope   Scope    `json:"scope"`
	Help    string   `json:"help"`
	Default string   `json:"default"`
	Choices []string `json:"choices,omitempty"`
	// Value is what applies, and Source where it came from.
	Value  string `json:"value,omitempty"`
	Source Source `json:"source"`
	// Global and ModelValue are the all-models and this-model layers, so a
	// client can show what clearing one would leave.
	Global     string `json:"global,omitempty"`
	ModelValue string `json:"model_value,omitempty"`
	LocalOnly  bool   `json:"local_only,omitempty"`
}

// View is every setting for one model, or for all models when Model is "".
type View struct {
	Model   string  `json:"model,omitempty"`
	Groups  []Group `json:"groups"`
	Entries []Entry `json:"settings"`
}

// NewView builds the view of resolved values.
func NewView(f *File, model string, vals []Value) View {
	view := View{Model: model, Groups: Groups}
	var global, mine map[string]string
	if f != nil {
		global, mine = f.Global, f.Models[model]
	}
	for _, v := range vals {
		d := v.Def
		e := Entry{
			Key: d.Key, Group: d.Group, Kind: d.Kind, Scope: d.Scope, Help: d.Help,
			Default: d.Default, Choices: d.Choices, Source: v.Source, LocalOnly: d.LocalOnly,
			Global: global[d.Key],
		}
		if model != "" {
			e.ModelValue = mine[d.Key]
		}
		if v.Set() {
			e.Value = v.Value
		}
		if d.Kind == Bool {
			e.Choices = []string{"on", "off"}
		}
		view.Entries = append(view.Entries, e)
	}
	return view
}

// Lookup finds an entry in the view.
func (v View) Lookup(key string) (Entry, bool) {
	for _, e := range v.Entries {
		if e.Key == key {
			return e, true
		}
	}
	return Entry{}, false
}
