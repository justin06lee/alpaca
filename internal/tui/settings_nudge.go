package tui

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/settings"
)

// ←/→ in the settings panel change the selected value where it stands: a
// number steps, a switch flips, a choice moves along. The new value shows at
// once and is saved when the keys pause, so holding an arrow down is one
// save, not twenty.

// nudgePause is how long the keys must rest before a nudged value is saved.
const nudgePause = 350 * time.Millisecond

type settingsFlushMsg struct {
	key string
	gen int
}

// doubling settings step by powers of two: a context of 8192 goes to
// 16384, not 8193.
var doubling = map[string]bool{
	"ctx-size": true, "batch-size": true, "ubatch-size": true, "cache-ram": true,
	"fit-ctx": true, "yarn-orig-ctx": true, "cache-reuse": true, "keep": true,
	"repeat-last-n": true, "dry-penalty-last-n": true, "max-tokens": true,
}

// shown is the value the panel shows for an entry: one nudged and not yet
// saved, the value that applies, or "" for the default.
func (p *settingsPanel) shown(e settings.Entry) string {
	if v, ok := p.nudged[e.Key]; ok {
		return v
	}
	return e.Value
}

// nudge works out the value one step from the current one, in direction
// dir (+1 or -1). ok is false for a setting that has no next value: free
// text, typed rather than stepped.
func nudge(e settings.Entry, current string, dir int) (string, bool) {
	d, found := settings.Lookup(e.Key)
	if !found {
		return "", false
	}
	switch d.Kind {
	case settings.Bool:
		if current == "" {
			current = e.Default
		}
		if current == "on" {
			return "off", true
		}
		return "on", true

	case settings.Enum:
		if current == "" {
			current = e.Default
		}
		i := slices.Index(d.Choices, current)
		if i < 0 {
			// Unset with a default that is not a choice ("off" for numa,
			// "the model's" for rope-scaling): start at an end.
			if dir > 0 {
				return d.Choices[0], true
			}
			return d.Choices[len(d.Choices)-1], true
		}
		return d.Choices[(i+dir+len(d.Choices))%len(d.Choices)], true

	case settings.Int, settings.Float:
		base, known := startingPoint(d, current, e.Default)
		var next float64
		switch {
		case d.Kind == settings.Int && doubling[d.Key]:
			switch {
			case !known:
				next = base
			case base <= 0 && dir > 0:
				next = 256
			case base <= 256 && dir < 0:
				next = 0
			case dir > 0:
				next = math.Pow(2, math.Floor(math.Log2(base))+1)
			default:
				next = math.Pow(2, math.Ceil(math.Log2(base))-1)
			}
		case d.Kind == settings.Int:
			next = base + float64(dir)
			if !known {
				next = base
			}
		default:
			step := floatStep(d)
			next = math.Round((base+float64(dir)*step)/step) * step
			if !known {
				next = base
			}
		}
		if d.Min != nil && next < *d.Min {
			next = *d.Min
		}
		if d.Max != nil && next > *d.Max {
			next = *d.Max
		}
		if d.Kind == settings.Int {
			return strconv.FormatInt(int64(next), 10), true
		}
		// Four places is finer than any step; it keeps 0.8-0.1 from
		// printing as 0.7000000000000001.
		return strconv.FormatFloat(math.Round(next*1e4)/1e4, 'f', -1, 64), true
	}
	return "", false
}

// startingPoint is the number a step starts from: the value, else the
// default when it is a number, else the low end of the range. known says
// it came from a number that applies; a first step from an unknown default
// lands on the starting point itself.
func startingPoint(d *settings.Def, current, def string) (float64, bool) {
	if f, err := strconv.ParseFloat(current, 64); err == nil {
		return f, true
	}
	head, _, _ := strings.Cut(def, ",")
	if f, err := strconv.ParseFloat(strings.TrimSpace(head), 64); err == nil {
		return f, true
	}
	if d.Min != nil && *d.Min > 0 {
		return *d.Min, false
	}
	return 0, false
}

// floatStep is a step in proportion to the setting's range: 0.05 for a
// probability, 0.1 for a temperature, 1 for a frequency base.
func floatStep(d *settings.Def) float64 {
	if d.Max == nil || d.Min == nil {
		return 0.1
	}
	switch span := *d.Max - *d.Min; {
	case span <= 1:
		return 0.05
	case span <= 20:
		return 0.1
	default:
		return 1
	}
}

// nudgeSelected steps the selected setting and schedules its save.
func (m *Model) nudgeSelected(dir int) tea.Cmd {
	p := m.settings
	e, ok := p.selected()
	if !ok {
		return nil
	}
	if e.LocalOnly {
		p.note, p.bad = e.Key+" is set on the server itself: alpaca config set "+e.Key+" …", true
		return nil
	}
	next, ok := nudge(e, p.shown(e), dir)
	if !ok {
		// Free text: type it instead.
		p.editing, p.edit = true, p.layerValue(e)
		return nil
	}
	if p.nudged == nil {
		p.nudged = map[string]string{}
	}
	p.nudged[e.Key] = next
	gen := p.bump(e.Key)
	p.note, p.bad, p.quiet = "", false, false
	return tea.Tick(nudgePause, func(time.Time) tea.Msg { return settingsFlushMsg{key: e.Key, gen: gen} })
}

// bump marks a new change to key, so an answer to an older one is not
// mistaken for the newest.
func (p *settingsPanel) bump(key string) int {
	if p.latest == nil {
		p.latest = map[string]int{}
	}
	p.gen++
	p.latest[key] = p.gen
	return p.gen
}

// flushNudge saves a nudged value once the keys have rested on it.
func (m *Model) flushNudge(msg settingsFlushMsg) tea.Cmd {
	p := m.settings
	if p == nil || p.latest[msg.key] != msg.gen {
		return nil
	}
	v, ok := p.nudged[msg.key]
	if !ok {
		return nil
	}
	p.busy = true
	return saveSetting(m.client, p.model, msg.key, v, false, msg.gen)
}
