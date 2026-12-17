// Package settings holds the knobs of alpaca's engine: llama.cpp's own
// options, given names, groups, checks and a line of help each, and set for
// every model, for one model, or for one session.
//
// A setting is either read when a model loads (context size, GPU layers, KV
// cache type — changing one restarts the model) or sent with each request
// (temperature, top-p, penalties — changing one takes effect on the next
// reply). Values are kept as canonical strings; this package turns them into
// llama-server flags and request fields.
package settings

import (
	"regexp"
)

// Kind is what a setting's value looks like.
type Kind string

const (
	Int   Kind = "int"
	Float Kind = "float"
	Bool  Kind = "bool"
	Enum  Kind = "enum"
	Text  Kind = "text"
)

// Scope is when a setting takes effect.
type Scope string

const (
	// Load settings are read when a model starts; changing one restarts it.
	Load Scope = "load"
	// Request settings travel with each chat request.
	Request Scope = "request"
)

// Group is a section of related settings.
type Group struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// Groups in the order they are shown.
var Groups = []Group{
	{"context", "Context & memory"},
	{"gpu", "GPU"},
	{"cpu", "CPU"},
	{"sampling", "Sampling"},
	{"penalties", "Repetition"},
	{"output", "Output"},
	{"reasoning", "Reasoning"},
	{"rope", "Long context (RoPE)"},
	{"speculative", "Speculative decoding"},
	{"engine", "Engine"},
}

// Def describes one setting.
type Def struct {
	Key   string
	Group string
	Kind  Kind
	Scope Scope
	Help  string
	// Default is what applies when nothing is set, as a person would say it.
	Default string

	// Flag is the llama-server flag a load setting becomes. For a Bool,
	// Flag is the "on" form and Off the "off" form; with no Off form an
	// unset or off value adds nothing.
	Flag string
	Off  string
	// Param is the request field a request setting becomes.
	Param string

	Choices  []string
	Min, Max *float64
	Pattern  *regexp.Regexp
	// PatternHelp says what Pattern wants, for the error.
	PatternHelp string
	// JSON marks a Text value that must be a JSON object.
	JSON bool
	// Duration marks a Text value that is a duration or "forever".
	Duration bool

	// LocalOnly settings can be changed on this machine only, never over
	// the API: they reach past what a client should control.
	LocalOnly bool
	// Engine settings are applied by alpaca's engine itself rather than
	// passed through as a flag.
	Engine bool
}

func num(f float64) *float64 { return &f }

var (
	layersPattern = regexp.MustCompile(`^(auto|all|\d{1,4})$`)
	splitPattern  = regexp.MustCompile(`^\d+(\.\d+)?(,\d+(\.\d+)?){0,15}$`)
	devicePattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]+(,[A-Za-z0-9_.:-]+){0,15}$`)
	chainPattern  = regexp.MustCompile(`^[a-z_]+(;[a-z_]+){0,15}$`)
	specPattern   = regexp.MustCompile(`^[a-z0-9-]+(,[a-z0-9-]+){0,7}$`)
	namePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,200}$`)
)

var cacheTypes = []string{"f32", "f16", "bf16", "f8_e4m3", "q8_0", "q4_0", "q4_1", "iq4_nl", "q5_0", "q5_1"}

// Defs is every setting, in display order within each group. The flags and
// defaults are llama-server's at the pinned build.
var Defs = []*Def{
	// --- context & memory -------------------------------------------------
	{Key: "ctx-size", Group: "context", Kind: Int, Scope: Load, Min: num(0), Max: num(1 << 24), Engine: true,
		Default: "8192, capped to the model",
		Help:    "Tokens of context the model keeps. 0 uses the model's full window, which can cost gigabytes of memory."},
	{Key: "batch-size", Group: "context", Kind: Int, Scope: Load, Flag: "--batch-size", Min: num(1), Max: num(1 << 20), Default: "2048",
		Help: "Logical batch size: how many prompt tokens are processed per step."},
	{Key: "ubatch-size", Group: "context", Kind: Int, Scope: Load, Flag: "--ubatch-size", Min: num(1), Max: num(1 << 20), Default: "512",
		Help: "Physical batch size. Larger is faster for long prompts and uses more memory."},
	{Key: "cache-type-k", Group: "context", Kind: Enum, Scope: Load, Flag: "--cache-type-k", Choices: cacheTypes, Default: "f16",
		Help: "Data type of the KV cache's keys. q8_0 halves its memory for a small quality cost."},
	{Key: "cache-type-v", Group: "context", Kind: Enum, Scope: Load, Flag: "--cache-type-v", Choices: cacheTypes, Default: "f16",
		Help: "Data type of the KV cache's values. A quantized V cache needs flash attention."},
	{Key: "flash-attn", Group: "context", Kind: Enum, Scope: Load, Flag: "--flash-attn", Choices: []string{"auto", "on", "off"}, Default: "auto",
		Help: "Flash attention: faster and leaner where the backend supports it."},
	{Key: "kv-offload", Group: "context", Kind: Bool, Scope: Load, Flag: "--kv-offload", Off: "--no-kv-offload", Default: "on",
		Help: "Keep the KV cache on the GPU. Off saves VRAM and slows generation."},
	{Key: "load-mode", Group: "context", Kind: Enum, Scope: Load, Flag: "--load-mode", Choices: []string{"auto", "none", "mmap", "mlock"}, Default: "auto",
		Help: "How weights are loaded: memory-mapped, read in, or locked in RAM so they never swap."},
	{Key: "cache-ram", Group: "context", Kind: Int, Scope: Load, Flag: "--cache-ram", Min: num(-1), Max: num(1 << 22), Default: "8192",
		Help: "MiB of RAM for cached prompts, reused across turns. -1 is no limit, 0 turns it off."},
	{Key: "cache-prompt", Group: "context", Kind: Bool, Scope: Load, Flag: "--cache-prompt", Off: "--no-cache-prompt", Default: "on",
		Help: "Reuse the processed prompt between turns, so a long chat does not start over each reply."},
	{Key: "cache-reuse", Group: "context", Kind: Int, Scope: Load, Flag: "--cache-reuse", Min: num(0), Max: num(1 << 20), Default: "0",
		Help: "Smallest chunk, in tokens, worth reusing from the cache by shifting it. 0 is off."},
	{Key: "context-shift", Group: "context", Kind: Bool, Scope: Load, Flag: "--context-shift", Off: "--no-context-shift", Default: "off",
		Help: "When the context fills, drop the oldest tokens and keep going instead of stopping."},
	{Key: "keep", Group: "context", Kind: Int, Scope: Load, Flag: "--keep", Min: num(-1), Max: num(1 << 24), Default: "0",
		Help: "Tokens at the start of the prompt kept when the context shifts. -1 keeps all of it."},
	{Key: "swa-full", Group: "context", Kind: Bool, Scope: Load, Flag: "--swa-full", Default: "off",
		Help: "Full-size cache for sliding-window attention models. More memory, better prompt reuse."},
	{Key: "parallel", Group: "context", Kind: Int, Scope: Load, Flag: "--parallel", Min: num(1), Max: num(256), Default: "1",
		Help: "Conversations served at once. Each gets an equal share of the context."},

	// --- GPU ----------------------------------------------------------------
	{Key: "n-gpu-layers", Group: "gpu", Kind: Text, Scope: Load, Flag: "--n-gpu-layers", Pattern: layersPattern, PatternHelp: "auto, all, or a number",
		Default: "auto", Help: "Layers kept on the GPU: auto fits what memory allows, all puts every one there, 0 runs on the CPU."},
	{Key: "fit", Group: "gpu", Kind: Enum, Scope: Load, Flag: "--fit", Choices: []string{"on", "off"}, Default: "on",
		Help: "Shrink settings you left unset until the model fits in device memory."},
	{Key: "fit-ctx", Group: "gpu", Kind: Int, Scope: Load, Flag: "--fit-ctx", Min: num(0), Max: num(1 << 24), Default: "4096",
		Help: "The smallest context fitting may shrink to."},
	{Key: "split-mode", Group: "gpu", Kind: Enum, Scope: Load, Flag: "--split-mode", Choices: []string{"none", "layer", "row", "tensor"}, Default: "layer",
		Help: "How a model spreads over several GPUs: by layer, by row, or not at all."},
	{Key: "tensor-split", Group: "gpu", Kind: Text, Scope: Load, Flag: "--tensor-split", Pattern: splitPattern, PatternHelp: "proportions like 3,1",
		Default: "even", Help: "Share of the model each GPU gets, like 3,1."},
	{Key: "main-gpu", Group: "gpu", Kind: Int, Scope: Load, Flag: "--main-gpu", Min: num(0), Max: num(64), Default: "0",
		Help: "The GPU used with split-mode none, or for intermediate results."},
	{Key: "device", Group: "gpu", Kind: Text, Scope: Load, Flag: "--device", Pattern: devicePattern, PatternHelp: "device names like Metal or CUDA0,CUDA1",
		Default: "all", Help: "Devices to offload to, comma-separated; none keeps everything on the CPU."},
	{Key: "cpu-moe", Group: "gpu", Kind: Bool, Scope: Load, Flag: "--cpu-moe", Default: "off",
		Help: "Keep every mixture-of-experts weight on the CPU: big MoE models on a small GPU."},
	{Key: "n-cpu-moe", Group: "gpu", Kind: Int, Scope: Load, Flag: "--n-cpu-moe", Min: num(0), Max: num(4096), Default: "0",
		Help: "Keep the experts of the first N layers on the CPU."},
	{Key: "op-offload", Group: "gpu", Kind: Bool, Scope: Load, Flag: "--op-offload", Off: "--no-op-offload", Default: "on",
		Help: "Run host tensor operations on the GPU."},
	{Key: "mmproj-offload", Group: "gpu", Kind: Bool, Scope: Load, Flag: "--mmproj-offload", Off: "--no-mmproj-offload", Default: "on",
		Help: "Put a vision model's image encoder on the GPU."},

	// --- CPU ----------------------------------------------------------------
	{Key: "threads", Group: "cpu", Kind: Int, Scope: Load, Flag: "--threads", Min: num(-1), Max: num(1024), Default: "auto",
		Help: "CPU threads for generation."},
	{Key: "threads-batch", Group: "cpu", Kind: Int, Scope: Load, Flag: "--threads-batch", Min: num(-1), Max: num(1024), Default: "same as threads",
		Help: "CPU threads for reading the prompt."},
	{Key: "prio", Group: "cpu", Kind: Int, Scope: Load, Flag: "--prio", Min: num(-1), Max: num(3), Default: "0",
		Help: "Thread priority: -1 low, 0 normal, 1 medium, 2 high, 3 realtime."},
	{Key: "poll", Group: "cpu", Kind: Int, Scope: Load, Flag: "--poll", Min: num(0), Max: num(100), Default: "50",
		Help: "How hard idle threads spin waiting for work, 0 to 100. Lower saves power."},
	{Key: "numa", Group: "cpu", Kind: Enum, Scope: Load, Flag: "--numa", Choices: []string{"distribute", "isolate", "numactl"}, Default: "off",
		Help: "NUMA placement for multi-socket machines."},
	{Key: "repack", Group: "cpu", Kind: Bool, Scope: Load, Flag: "--repack", Off: "--no-repack", Default: "on",
		Help: "Repack weights into the layout this CPU runs fastest."},

	// --- sampling -------------------------------------------------------------
	{Key: "temperature", Group: "sampling", Kind: Float, Scope: Request, Param: "temperature", Min: num(0), Max: num(5), Default: "0.8",
		Help: "Randomness. 0 always picks the likeliest token; higher is more varied."},
	{Key: "top-k", Group: "sampling", Kind: Int, Scope: Request, Param: "top_k", Min: num(0), Max: num(1 << 20), Default: "40",
		Help: "Pick only among the K likeliest tokens. 0 turns it off."},
	{Key: "top-p", Group: "sampling", Kind: Float, Scope: Request, Param: "top_p", Min: num(0), Max: num(1), Default: "0.95",
		Help: "Pick only among the tokens making up this much probability. 1 turns it off."},
	{Key: "min-p", Group: "sampling", Kind: Float, Scope: Request, Param: "min_p", Min: num(0), Max: num(1), Default: "0.05",
		Help: "Drop tokens less likely than this fraction of the top one."},
	{Key: "typical-p", Group: "sampling", Kind: Float, Scope: Request, Param: "typical_p", Min: num(0), Max: num(1), Default: "1",
		Help: "Locally typical sampling. 1 turns it off."},
	{Key: "top-n-sigma", Group: "sampling", Kind: Float, Scope: Request, Param: "top_n_sigma", Min: num(-1), Max: num(100), Default: "-1",
		Help: "Keep tokens within N standard deviations of the top logit. -1 turns it off."},
	{Key: "xtc-probability", Group: "sampling", Kind: Float, Scope: Request, Param: "xtc_probability", Min: num(0), Max: num(1), Default: "0",
		Help: "Chance of excluding the top choices (XTC), for more creative text. 0 turns it off."},
	{Key: "xtc-threshold", Group: "sampling", Kind: Float, Scope: Request, Param: "xtc_threshold", Min: num(0), Max: num(1), Default: "0.1",
		Help: "Probability a token needs for XTC to consider excluding it."},
	{Key: "dynatemp-range", Group: "sampling", Kind: Float, Scope: Request, Param: "dynatemp_range", Min: num(0), Max: num(5), Default: "0",
		Help: "Let temperature vary by this much with the model's certainty. 0 turns it off."},
	{Key: "dynatemp-exp", Group: "sampling", Kind: Float, Scope: Request, Param: "dynatemp_exponent", Min: num(0), Max: num(10), Default: "1",
		Help: "Exponent of dynamic temperature."},
	{Key: "mirostat", Group: "sampling", Kind: Enum, Scope: Request, Param: "mirostat", Choices: []string{"0", "1", "2"}, Default: "0",
		Help: "Mirostat: aim for a steady surprise level instead of top-k/top-p. 1 or 2 turns it on."},
	{Key: "mirostat-lr", Group: "sampling", Kind: Float, Scope: Request, Param: "mirostat_eta", Min: num(0), Max: num(1), Default: "0.1",
		Help: "Mirostat learning rate (eta)."},
	{Key: "mirostat-ent", Group: "sampling", Kind: Float, Scope: Request, Param: "mirostat_tau", Min: num(0), Max: num(20), Default: "5",
		Help: "Mirostat target entropy (tau)."},
	{Key: "samplers", Group: "sampling", Kind: Text, Scope: Request, Param: "samplers", Pattern: chainPattern, PatternHelp: "sampler names separated by ;",
		Default: "penalties;dry;top_n_sigma;top_k;typ_p;top_p;min_p;xtc;temperature",
		Help:    "The samplers applied, in order, separated by ;."},
	{Key: "seed", Group: "sampling", Kind: Int, Scope: Request, Param: "seed", Min: num(-1), Max: num(4294967295), Default: "random",
		Help: "Random seed. Set one, with the same prompt, to get the same reply again."},

	// --- repetition -------------------------------------------------------------
	{Key: "repeat-penalty", Group: "penalties", Kind: Float, Scope: Request, Param: "repeat_penalty", Min: num(0), Max: num(10), Default: "1",
		Help: "Penalty for repeating recent tokens. 1 turns it off; 1.1 is a gentle nudge."},
	{Key: "repeat-last-n", Group: "penalties", Kind: Int, Scope: Request, Param: "repeat_last_n", Min: num(-1), Max: num(1 << 20), Default: "64",
		Help: "How many recent tokens the repeat penalty looks at. -1 is the whole context."},
	{Key: "presence-penalty", Group: "penalties", Kind: Float, Scope: Request, Param: "presence_penalty", Min: num(-2), Max: num(2), Default: "0",
		Help: "Penalty for any token already used, pushing toward new topics."},
	{Key: "frequency-penalty", Group: "penalties", Kind: Float, Scope: Request, Param: "frequency_penalty", Min: num(-2), Max: num(2), Default: "0",
		Help: "Penalty growing with how often a token has been used."},
	{Key: "dry-multiplier", Group: "penalties", Kind: Float, Scope: Request, Param: "dry_multiplier", Min: num(0), Max: num(10), Default: "0",
		Help: "DRY: penalize repeating longer sequences. 0.8 is a common start; 0 turns it off."},
	{Key: "dry-base", Group: "penalties", Kind: Float, Scope: Request, Param: "dry_base", Min: num(1), Max: num(10), Default: "1.75",
		Help: "How fast the DRY penalty grows with the repeat's length."},
	{Key: "dry-allowed-length", Group: "penalties", Kind: Int, Scope: Request, Param: "dry_allowed_length", Min: num(0), Max: num(1 << 16), Default: "2",
		Help: "Repeats this long or shorter are not penalized by DRY."},
	{Key: "dry-penalty-last-n", Group: "penalties", Kind: Int, Scope: Request, Param: "dry_penalty_last_n", Min: num(-1), Max: num(1 << 20), Default: "64",
		Help: "How many recent tokens DRY looks at. -1 is the whole context."},

	// --- output ----------------------------------------------------------------
	{Key: "max-tokens", Group: "output", Kind: Int, Scope: Request, Param: "max_tokens", Min: num(-1), Max: num(1 << 24), Default: "no limit",
		Help: "Longest reply, in tokens. -1 is no limit."},
	{Key: "ignore-eos", Group: "output", Kind: Bool, Scope: Request, Param: "ignore_eos", Default: "off",
		Help: "Keep generating past the end-of-text token. For benchmarks, not chats."},

	// --- reasoning --------------------------------------------------------------
	{Key: "reasoning-budget", Group: "reasoning", Kind: Int, Scope: Load, Flag: "--reasoning-budget", Min: num(-1), Max: num(1 << 20), Default: "-1",
		Help: "Most tokens a model may spend thinking. -1 is no limit, 0 ends thinking at once."},
	{Key: "chat-template-kwargs", Group: "reasoning", Kind: Text, Scope: Load, Flag: "--chat-template-kwargs", JSON: true, Default: "none",
		Help: `Extra variables for the chat template, as a JSON object, like {"enable_thinking":false}.`},

	// --- RoPE ------------------------------------------------------------------
	{Key: "rope-scaling", Group: "rope", Kind: Enum, Scope: Load, Flag: "--rope-scaling", Choices: []string{"none", "linear", "yarn"}, Default: "the model's",
		Help: "How positions are stretched to run past the trained context."},
	{Key: "rope-scale", Group: "rope", Kind: Float, Scope: Load, Flag: "--rope-scale", Min: num(0.0001), Max: num(1024), Default: "the model's",
		Help: "Context scaling factor: 4 stretches the context four times."},
	{Key: "rope-freq-base", Group: "rope", Kind: Float, Scope: Load, Flag: "--rope-freq-base", Min: num(1), Max: num(1e12), Default: "the model's",
		Help: "RoPE base frequency, for NTK-aware scaling."},
	{Key: "rope-freq-scale", Group: "rope", Kind: Float, Scope: Load, Flag: "--rope-freq-scale", Min: num(0.0001), Max: num(1024), Default: "the model's",
		Help: "RoPE frequency scaling: 0.25 stretches the context four times."},
	{Key: "yarn-orig-ctx", Group: "rope", Kind: Int, Scope: Load, Flag: "--yarn-orig-ctx", Min: num(0), Max: num(1 << 24), Default: "the model's",
		Help: "YaRN: the context the model was trained with."},
	{Key: "yarn-ext-factor", Group: "rope", Kind: Float, Scope: Load, Flag: "--yarn-ext-factor", Min: num(-1), Max: num(100), Default: "auto",
		Help: "YaRN extrapolation mix factor."},
	{Key: "yarn-attn-factor", Group: "rope", Kind: Float, Scope: Load, Flag: "--yarn-attn-factor", Min: num(-1), Max: num(100), Default: "auto",
		Help: "YaRN attention magnitude scale."},
	{Key: "yarn-beta-slow", Group: "rope", Kind: Float, Scope: Load, Flag: "--yarn-beta-slow", Min: num(-1), Max: num(1000), Default: "auto",
		Help: "YaRN high correction dimension."},
	{Key: "yarn-beta-fast", Group: "rope", Kind: Float, Scope: Load, Flag: "--yarn-beta-fast", Min: num(-1), Max: num(1000), Default: "auto",
		Help: "YaRN low correction dimension."},

	// --- speculative decoding ---------------------------------------------------
	{Key: "draft-model", Group: "speculative", Kind: Text, Scope: Load, Engine: true, Pattern: namePattern, PatternHelp: "an installed model's name",
		Default: "none", Help: "A small installed model that drafts tokens for this one to check: faster replies, same output."},
	{Key: "spec-type", Group: "speculative", Kind: Text, Scope: Load, Flag: "--spec-type", Pattern: specPattern, PatternHelp: "types like draft-simple or ngram-simple",
		Default: "none", Help: "Kinds of speculative decoding to use, like ngram-simple, which needs no draft model."},
	{Key: "draft-max", Group: "speculative", Kind: Int, Scope: Load, Flag: "--spec-draft-n-max", Min: num(0), Max: num(256), Default: "3",
		Help: "Most tokens drafted at a time."},
	{Key: "draft-min", Group: "speculative", Kind: Int, Scope: Load, Flag: "--spec-draft-n-min", Min: num(0), Max: num(256), Default: "0",
		Help: "Fewest drafted tokens worth checking."},
	{Key: "draft-p-min", Group: "speculative", Kind: Float, Scope: Load, Flag: "--spec-draft-p-min", Min: num(0), Max: num(1), Default: "0",
		Help: "How sure the draft model must be to keep drafting."},
	{Key: "draft-gpu-layers", Group: "speculative", Kind: Text, Scope: Load, Flag: "--spec-draft-ngl", Pattern: layersPattern, PatternHelp: "auto, all, or a number",
		Default: "auto", Help: "Layers of the draft model kept on the GPU."},

	// --- engine -----------------------------------------------------------------
	{Key: "keep-alive", Group: "engine", Kind: Text, Scope: Load, Engine: true, Duration: true, Default: "5m",
		Help: "How long a model stays loaded after its last reply, like 30m; forever keeps it loaded."},
	{Key: "extra-args", Group: "engine", Kind: Text, Scope: Load, Engine: true, LocalOnly: true, Default: "none",
		Help: "Any other llama-server flags, passed as written. Set on this machine only."},
}

// aliases are short names people reach for.
var aliases = map[string]string{
	"ctx":         "ctx-size",
	"context":     "ctx-size",
	"num-ctx":     "ctx-size",
	"temp":        "temperature",
	"ngl":         "n-gpu-layers",
	"gpu-layers":  "n-gpu-layers",
	"fa":          "flash-attn",
	"t":           "threads",
	"batch":       "batch-size",
	"ubatch":      "ubatch-size",
	"num-predict": "max-tokens",
	"n-predict":   "max-tokens",
	"predict":     "max-tokens",
	"draft":       "draft-model",
}

var byKey = func() map[string]*Def {
	m := make(map[string]*Def, len(Defs))
	for _, d := range Defs {
		m[d.Key] = d
	}
	return m
}()

// Lookup finds a setting by its key or a common short name. Underscores
// work as well as dashes, so llama.cpp's request names are understood too.
func Lookup(key string) (*Def, bool) {
	k := normalizeKey(key)
	if d, ok := byKey[k]; ok {
		return d, true
	}
	if real, ok := aliases[k]; ok {
		return byKey[real], true
	}
	for _, d := range Defs {
		if d.Param != "" && normalizeKey(d.Param) == k {
			return d, true
		}
	}
	return nil, false
}

func normalizeKey(key string) string {
	b := []byte(key)
	for i, c := range b {
		switch {
		case c == '_':
			b[i] = '-'
		case c >= 'A' && c <= 'Z':
			b[i] = c + 'a' - 'A'
		}
	}
	for len(b) > 0 && b[0] == '-' {
		b = b[1:]
	}
	return string(b)
}

// GroupTitle is a group's display title.
func GroupTitle(key string) string {
	for _, g := range Groups {
		if g.Key == key {
			return g.Title
		}
	}
	return key
}
