package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/engine"
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/settings"
)

func showUsage(w io.Writer) {
	fmt.Fprint(w, strings.TrimLeft(`
alpaca show — everything about an installed model

  alpaca show qwen3:8b

  --metadata       every key in the GGUF header, not only the main ones
  --template       print the chat template
  --command        print only the llama-server command line it runs with
  --json           print it all as JSON
  --local          a model on this machine, even when a server is linked
  --profile NAME   a model on a linked server

`, "\n"))
}

func runShow(args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	fs.Usage = func() { showUsage(fs.Output()) }
	allMeta := fs.Bool("metadata", false, "")
	template := fs.Bool("template", false, "")
	command := fs.Bool("command", false, "")
	asJSON := fs.Bool("json", false, "")
	local := fs.Bool("local", false, "")
	profileName := fs.String("profile", "", "")
	flags, pos := separateFlags(fs, args)
	if err := parseFlags(fs, flags); err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageMistake(fs, "name one model: alpaca show qwen3:8b")
	}

	t, err := resolveTarget(*profileName, *local)
	if err != nil {
		return err
	}
	ctx, cancel := contextWithTimeout(30 * time.Second)
	defer cancel()

	var (
		report *models.Report
		view   settings.View
	)
	if t.local {
		report, view, err = showLocal(ctx, pos[0])
	} else {
		var c *client.Client
		var stop func()
		c, stop, err = t.dial(ctx, "", "", buildVersion(), client.Options{})
		if err != nil {
			return err
		}
		defer stop()
		if report, err = c.Show(ctx, pos[0]); err == nil {
			view, err = c.Settings(ctx, report.Model.Name)
		}
	}
	if err != nil {
		return err
	}

	switch {
	case *asJSON:
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			*models.Report
			Settings settings.View `json:"settings"`
		}{report, view})
	case *template:
		if report.ChatTemplate == "" {
			return fmt.Errorf("%s has no chat template", report.Model.Name)
		}
		fmt.Println(report.ChatTemplate)
		return nil
	case *command:
		fmt.Println(shellJoin(report.Command))
		return nil
	}
	printReport(os.Stdout, stylesFor(os.Stdout), report, view, *allMeta)
	return nil
}

// showLocal reads a model on this machine without starting anything.
func showLocal(ctx context.Context, name string) (*models.Report, settings.View, error) {
	store, err := models.OpenDefault()
	if err != nil {
		return nil, settings.View{}, err
	}
	binary, _, err := engine.Locate()
	if err != nil {
		binary = "llama-server"
	}
	mgr := engine.New(engineOptions(binary, store, nil, nil))
	report, err := mgr.Show(ctx, name)
	if err != nil {
		return nil, settings.View{}, err
	}
	view, err := mgr.Settings(ctx, report.Model.Name)
	return report, view, err
}

// mainMetadata are the header keys that say how a model is built; the rest
// come out with --metadata.
var mainMetadata = []string{
	"block_count", "embedding_length", "feed_forward_length", "attention.head_count",
	"attention.head_count_kv", "attention.key_length", "attention.sliding_window",
	"rope.freq_base", "rope.dimension_count", "rope.scaling.type", "rope.scaling.factor",
	"expert_count", "expert_used_count", "expert_shared_count", "vocab_size",
	"context_length", "pooling_type",
}

func printReport(w io.Writer, st cliStyle, r *models.Report, view settings.View, allMeta bool) {
	m := r.Model
	fmt.Fprintln(w, st.title.Render(m.Name)+"  "+st.muted.Render(sourceLabel(m)))
	fmt.Fprintln(w)

	row := func(label, value string) {
		if value == "" {
			return
		}
		fmt.Fprintln(w, "  "+st.muted.Render(padRight(label, 14))+value)
	}
	kind := string(m.Kind)
	if m.Tools {
		kind += " · tools"
	}
	if m.Projector != "" {
		kind += " · vision"
	}
	row("kind", kind)
	row("architecture", m.Architecture)
	params := m.ParameterSize
	if r.ParameterCount > 0 {
		params += st.muted.Render("  (" + groupDigits(r.ParameterCount) + ")")
	}
	row("parameters", params)
	row("quantization", m.Quantization)
	row("size", client.HumanBytes(m.Size))
	if r.Blocks > 0 {
		row("layers", strconv.Itoa(r.Blocks))
	}
	ctxLine := ""
	if m.ContextLength > 0 {
		ctxLine = groupDigits(uint64(m.ContextLength)) + " trained"
	}
	if used := flagIn(r.Command, "--ctx-size"); used != "" {
		if used == "0" {
			used = "all of it"
		} else if n, err := strconv.Atoi(used); err == nil {
			used = groupDigits(uint64(n))
		}
		ctxLine += st.muted.Render(" · ") + used + " in use"
	}
	row("context", ctxLine)
	loaded := "no"
	if r.Loaded {
		loaded = st.accent.Render("yes")
	}
	row("loaded", loaded)
	row("weights", r.Path)

	if len(r.Tensors) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "  "+st.bold.Render("Tensors")+"  "+st.muted.Render(strconv.Itoa(r.TensorCount)+" in all"))
		var total uint64
		for _, t := range r.Tensors {
			total += t.Params
		}
		for _, t := range r.Tensors {
			share := float64(t.Params) / float64(max(total, 1))
			bar := int(share*20 + 0.5)
			fmt.Fprintf(w, "    %s%s%s  %s\n",
				padRight(t.Type, 9),
				st.accent.Render(strings.Repeat("━", bar)), st.faint.Render(strings.Repeat("─", 20-bar)),
				st.muted.Render(fmt.Sprintf("%3.0f%%  %d tensors", share*100, t.Tensors)))
		}
	}

	if len(r.Metadata) > 0 {
		fmt.Fprintln(w)
		var rows [][2]string
		for _, kv := range r.Metadata {
			if allMeta {
				rows = append(rows, [2]string{kv.Key, kv.Value})
				continue
			}
			short := strings.TrimPrefix(kv.Key, m.Architecture+".")
			for _, want := range mainMetadata {
				if short == want && short != kv.Key {
					rows = append(rows, [2]string{short, kv.Value})
				}
			}
		}
		title := "  " + st.bold.Render("Architecture")
		if allMeta {
			title = "  " + st.bold.Render("Metadata")
		} else {
			title += "  " + st.muted.Render("--metadata for all "+strconv.Itoa(len(r.Metadata))+" keys")
		}
		fmt.Fprintln(w, title)
		width := 0
		for _, kv := range rows {
			width = max(width, len(kv[0]))
		}
		for _, kv := range rows {
			fmt.Fprintln(w, "    "+st.muted.Render(padRight(kv[0], width+2))+kv[1])
		}
	}

	var set []settings.Entry
	for _, e := range view.Entries {
		if e.Value != "" {
			set = append(set, e)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  "+st.bold.Render("Settings")+"  "+st.muted.Render("alpaca config --model "+m.Name+" for all of them"))
	if len(set) == 0 {
		fmt.Fprintln(w, "    "+st.faint.Render("all at llama.cpp's defaults"))
	}
	for _, e := range set {
		fmt.Fprintln(w, "    "+padRight(e.Key, 22)+st.accent.Render(e.Value)+"  "+st.muted.Render(string(e.Source)))
	}

	if len(r.Command) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "  "+st.bold.Render("Runs as"))
		for _, line := range wrapCommand(r.Command) {
			fmt.Fprintln(w, "    "+st.muted.Render(line))
		}
	}
	if r.ChatTemplate != "" {
		fmt.Fprintln(w)
		fmt.Fprintln(w, st.faint.Render("  --template prints its chat template · --json prints everything"))
	}
}

func flagIn(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func groupDigits(n uint64) string {
	s := strconv.FormatUint(n, 10)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// wrapCommand puts each flag and its value on a line of its own.
func wrapCommand(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	lines := []string{shellQuote(args[0])}
	for i := 1; i < len(args); i++ {
		line := shellQuote(args[i])
		if strings.HasPrefix(args[i], "-") && i+1 < len(args) && isValue(args[i+1]) {
			line += " " + shellQuote(args[i+1])
			i++
		}
		lines = append(lines, "  "+line)
	}
	for i := range lines[:len(lines)-1] {
		lines[i] += " \\"
	}
	return lines
}

// isValue tells a flag's value from the next flag: a negative number is a
// value.
func isValue(s string) bool {
	return !strings.HasPrefix(s, "-") || (len(s) > 1 && s[1] >= '0' && s[1] <= '9')
}

func shellJoin(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

func shellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`*?[]{}()<>|&;#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
