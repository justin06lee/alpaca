package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/engine"
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/settings"
)

func configUsage(w io.Writer) {
	fmt.Fprint(w, strings.TrimLeft(`
alpaca config — llama.cpp's settings, for every model or for one

  alpaca config                          every setting, grouped, and where it comes from
  alpaca config get temperature          one setting: its value, default and what it does
  alpaca config set temperature 0.6      set it for every model
  alpaca config set ctx 32768 --model qwen3:8b
                                         set it for one model, over the all-models value
  alpaca config set temp=0.6 top-k=20    several at once
  alpaca config unset temperature        go back to the layer below
  alpaca config reset --model qwen3:8b   clear everything set for that model

  --model NAME     the model to read or change, rather than all models
  --changed        list only what has been set
  --json           print the settings as JSON
  --local          this machine's engine, even when a server is linked
  --profile NAME   a linked server's engine

A value set for a model beats the one for all models, which beats the
model's own recommendation, which beats llama.cpp's default. --set KEY=VALUE
on chat, ask and serve beats them all, for that run only.

Load settings (context, GPU, cache) restart the model on its next reply;
the rest apply to the next reply as they are.

`, "\n"))
}

// separateFlags separates flags from positional arguments wherever they are
// given, so `config set seed -1 --model x` reads as meant: a value that
// looks like a negative number is a value, not a flag.
func separateFlags(fs *flag.FlagSet, args []string) (flags, pos []string) {
	negative := regexp.MustCompile(`^-\d`)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return flags, append(pos, args[i+1:]...)
		case !strings.HasPrefix(a, "-") || a == "-" || negative.MatchString(a):
			pos = append(pos, a)
		default:
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if strings.Contains(name, "=") {
				continue
			}
			if f := fs.Lookup(name); f != nil {
				if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
					continue
				}
				if i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
		}
	}
	return flags, pos
}

// configTarget reads and writes settings on this machine directly, or on a
// linked server through its API.
type configTarget struct {
	local  *settings.Store
	store  *models.Store
	remote *client.Client
	where  string
}

func (t *configTarget) view(ctx context.Context, model string) (settings.View, error) {
	if t.remote != nil {
		return t.remote.Settings(ctx, model)
	}
	f, err := t.local.Load()
	if err != nil {
		return settings.View{}, err
	}
	var rec map[string]string
	if model != "" {
		m, err := t.store.Get(model)
		if err != nil {
			return settings.View{}, err
		}
		model, rec = m.Name, engine.Recommended(m)
	}
	return settings.NewView(f, model, settings.Resolve(f, model, nil, rec)), nil
}

func (t *configTarget) update(ctx context.Context, model string, set map[string]string, unset []string) (settings.View, error) {
	if t.remote != nil {
		return t.remote.UpdateSettings(ctx, model, set, unset)
	}
	if model != "" {
		m, err := t.store.Get(model)
		if err != nil {
			return settings.View{}, err
		}
		model = m.Name
	}
	_, err := t.local.Update(func(f *settings.File) error {
		for _, k := range unset {
			if _, err := f.Unset(model, k); err != nil {
				return err
			}
		}
		for k, v := range set {
			if _, err := f.Set(model, k, v); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return settings.View{}, err
	}
	return t.view(ctx, model)
}

func openConfigTarget(profileName string, local bool) (*configTarget, func(), error) {
	t, err := resolveTarget(profileName, local)
	if err != nil {
		return nil, nil, err
	}
	if t.local {
		st, err := settings.OpenDefault()
		if err != nil {
			return nil, nil, err
		}
		store, err := models.OpenDefault()
		if err != nil {
			return nil, nil, err
		}
		return &configTarget{local: st, store: store, where: "this machine"}, func() {}, nil
	}
	ctx, cancel := contextWithTimeout(30 * time.Second)
	defer cancel()
	c, stop, err := t.dial(ctx, "", "", buildVersion(), client.Options{})
	if err != nil {
		return nil, nil, err
	}
	return &configTarget{remote: c, where: t.profile.Name}, stop, nil
}

func runConfig(args []string) error {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	fs.Usage = func() { configUsage(fs.Output()) }
	model := fs.String("model", "", "")
	changed := fs.Bool("changed", false, "")
	asJSON := fs.Bool("json", false, "")
	local := fs.Bool("local", false, "")
	profileName := fs.String("profile", "", "")
	flags, pos := separateFlags(fs, args)
	if err := parseFlags(fs, flags); err != nil {
		return err
	}
	if *local && *profileName != "" {
		return usageMistake(fs, "--local and --profile pick different machines; use one")
	}

	verb := "list"
	if len(pos) > 0 {
		verb, pos = pos[0], pos[1:]
	}
	switch verb {
	case "list", "ls", "show":
		if len(pos) > 0 {
			return usageMistake(fs, "config lists everything; use `config get KEY` for one setting")
		}
	case "get":
		if len(pos) != 1 {
			return usageMistake(fs, "name one setting: alpaca config get temperature")
		}
	case "set":
		if len(pos) == 0 {
			return usageMistake(fs, "say what to set: alpaca config set temperature 0.6")
		}
	case "unset", "rm":
		if len(pos) == 0 {
			return usageMistake(fs, "name the settings to clear: alpaca config unset temperature")
		}
	case "reset":
		if len(pos) > 0 {
			return usageMistake(fs, "reset takes no settings; it clears every one at that level (--model for one model)")
		}
	default:
		return usageMistake(fs, fmt.Sprintf("unknown config command %q", verb))
	}

	t, stop, err := openConfigTarget(*profileName, *local)
	if err != nil {
		return err
	}
	defer stop()
	ctx, cancel := contextWithTimeout(30 * time.Second)
	defer cancel()
	st := stylesFor(os.Stdout)

	switch verb {
	case "list", "ls", "show":
		view, err := t.view(ctx, *model)
		if err != nil {
			return err
		}
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(view)
		}
		printSettings(os.Stdout, st, view, *changed, t)
		return nil

	case "get":
		d, ok := settings.Lookup(pos[0])
		if !ok {
			return settings.UnknownError(pos[0])
		}
		view, err := t.view(ctx, *model)
		if err != nil {
			return err
		}
		e, _ := view.Lookup(d.Key)
		printEntry(os.Stdout, st, view, e)
		return nil

	case "set":
		set, err := assignments(pos)
		if err != nil {
			return err
		}
		view, err := t.update(ctx, *model, set, nil)
		if err != nil {
			return err
		}
		keys := make([]string, 0, len(set))
		for key := range set {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			d, _ := settings.Lookup(key)
			e, _ := view.Lookup(d.Key)
			fmt.Printf("  %s %s = %s  %s\n", st.accent.Render("✓"), d.Key, st.accent.Render(e.Value), st.muted.Render(scopeLabel(view.Model)+applyNote(d)))
		}
		return nil

	case "unset", "rm":
		for _, k := range pos {
			if _, ok := settings.Lookup(k); !ok {
				return settings.UnknownError(k)
			}
		}
		view, err := t.update(ctx, *model, nil, pos)
		if err != nil {
			return err
		}
		for _, k := range pos {
			d, _ := settings.Lookup(k)
			e, _ := view.Lookup(d.Key)
			now := e.Default + " (default)"
			if e.Value != "" {
				now = e.Value + " (" + string(e.Source) + ")"
			}
			fmt.Printf("  %s %s cleared %s — now %s\n", st.accent.Render("✓"), d.Key, st.muted.Render(scopeLabel(view.Model)), now)
		}
		return nil

	case "reset":
		view, err := t.view(ctx, *model)
		if err != nil {
			return err
		}
		var keys []string
		for _, e := range view.Entries {
			if (view.Model == "" && e.Global != "") || (view.Model != "" && e.ModelValue != "") {
				keys = append(keys, e.Key)
			}
		}
		if len(keys) == 0 {
			fmt.Println("  nothing set " + scopeLabel(view.Model))
			return nil
		}
		if _, err := t.update(ctx, *model, nil, keys); err != nil {
			return err
		}
		fmt.Printf("  %s cleared %d setting%s %s\n", st.accent.Render("✓"), len(keys), plural(len(keys)), scopeLabel(view.Model))
		return nil
	}
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// assignments reads "key value" pairs or key=value words.
func assignments(pos []string) (map[string]string, error) {
	set := map[string]string{}
	for i := 0; i < len(pos); i++ {
		if k, v, ok := strings.Cut(pos[i], "="); ok {
			set[k] = v
			continue
		}
		if i+1 >= len(pos) {
			return nil, fmt.Errorf("%s needs a value: alpaca config set %s VALUE", pos[i], pos[i])
		}
		set[pos[i]] = pos[i+1]
		i++
	}
	// Check them all before writing any.
	out := map[string]string{}
	for k, v := range set {
		d, ok := settings.Lookup(k)
		if !ok {
			return nil, settings.UnknownError(k)
		}
		if _, err := d.Normalize(v); err != nil {
			return nil, err
		}
		out[d.Key] = v
	}
	return out, nil
}

func scopeLabel(model string) string {
	if model == "" {
		return "for all models"
	}
	return "for " + model
}

func applyNote(d *settings.Def) string {
	if d.Scope == settings.Load {
		return " · the model reloads with it on its next reply"
	}
	return " · from the next reply"
}

// printSettings lays the settings out by group: name, value, and where the
// value came from, with defaults dimmed so what was set stands out.
func printSettings(w io.Writer, st cliStyle, view settings.View, onlySet bool, t *configTarget) {
	title := "llama.cpp settings " + scopeLabel(view.Model)
	if t.remote != nil {
		title += " on " + t.where
	}
	fmt.Fprintln(w, st.title.Render(title))

	const keyWidth, valueWidth = 22, 30
	shown := 0
	for _, g := range view.Groups {
		var rows []string
		for _, e := range view.Entries {
			if e.Group != g.Key || (onlySet && e.Value == "") {
				continue
			}
			key := padRight(e.Key, keyWidth)
			var value, source string
			if e.Value != "" {
				value = st.accent.Render(padRight(ansi.Truncate(e.Value, valueWidth, "…"), valueWidth))
				source = st.muted.Render(string(e.Source))
			} else {
				value = st.faint.Render(padRight(ansi.Truncate(e.Default, valueWidth, "…"), valueWidth))
			}
			rows = append(rows, "    "+key+value+"  "+source)
		}
		if len(rows) == 0 {
			continue
		}
		shown += len(rows)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "  "+st.bold.Render(g.Title))
		for _, r := range rows {
			fmt.Fprintln(w, strings.TrimRight(r, " "))
		}
	}
	fmt.Fprintln(w)
	if shown == 0 {
		fmt.Fprintln(w, "  nothing set "+scopeLabel(view.Model)+" — every model runs on its defaults")
		fmt.Fprintln(w)
	}
	hint := "alpaca config get KEY explains one · alpaca config set KEY VALUE [--model NAME] changes it"
	fmt.Fprintln(w, st.muted.Render("  "+hint))
	if t.local != nil {
		fmt.Fprintln(w, st.faint.Render("  saved in "+t.local.Path()))
	}
}

func padRight(s string, n int) string {
	if pad := n - lipgloss.Width(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s + " "
}

// printEntry explains one setting in full.
func printEntry(w io.Writer, st cliStyle, view settings.View, e settings.Entry) {
	fmt.Fprintln(w, st.title.Render(e.Key)+"  "+st.muted.Render(settings.GroupTitle(e.Group)))
	fmt.Fprintln(w, "  "+e.Help)
	fmt.Fprintln(w)
	row := func(label, value string) {
		fmt.Fprintln(w, "  "+st.muted.Render(padRight(label, 14))+value)
	}
	if e.Value != "" {
		row("value", st.accent.Render(e.Value)+"  "+st.muted.Render("from "+string(e.Source)))
	} else {
		row("value", "the default")
	}
	row("default", e.Default)
	if view.Model != "" {
		row("all models", orDash(e.Global))
		row("this model", orDash(e.ModelValue))
	}
	if len(e.Choices) > 0 {
		row("choices", strings.Join(e.Choices, " · "))
	}
	when := "each reply"
	if e.Scope == settings.Load {
		when = "when the model loads (changing it reloads the model)"
	}
	row("applies", when)
	if e.LocalOnly {
		row("set from", "this machine only")
	}
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// setFlag collects --set KEY=VALUE, checked as it is read.
type setFlag map[string]string

func (s setFlag) String() string { return "" }

func (s setFlag) Set(v string) error {
	key, value, err := settings.ParseAssignment(v)
	if err != nil {
		return err
	}
	s[key] = value
	return nil
}

// sessionFor checks --set against where the models run: it only reaches
// alpaca's own engine on this machine.
func sessionFor(sets setFlag, t *target, ollamaURL string) (map[string]string, error) {
	if len(sets) == 0 {
		return nil, nil
	}
	if ollamaURL != "" {
		return nil, errors.New("--set configures alpaca's own engine; Ollama keeps its own settings")
	}
	if !t.local {
		return nil, fmt.Errorf("--set changes this machine's engine; for %s use `alpaca config set KEY VALUE --profile %s`", t.profile.Name, t.profile.Name)
	}
	return sets, nil
}
