package ollama

import "strings"

// Reasoning models think before they answer. Ollama separates that reasoning
// into its own field for the models whose format it knows how to parse; for
// the rest — any model whose template it treats as plain text — the reasoning
// arrives inline, at the head of the reply, wrapped in these tags.
//
// Left in, it is presented as the answer: a markdown renderer drops the tags
// as unknown HTML and prints the model talking to itself, and the text is
// stored in the conversation and sent back to the model on every later turn.
const (
	thinkOpen  = "<think>"
	thinkClose = "</think>"
)

type thinkState int

const (
	// thinkUndecided is the start of a reply: nothing but whitespace, or the
	// beginning of what may turn out to be the opening tag, has arrived.
	thinkUndecided thinkState = iota
	// thinkInside is between the tags; everything is reasoning.
	thinkInside
	// thinkJustClosed is after the closing tag, before the answer's first
	// visible character — the blank lines in between belong to neither.
	thinkJustClosed
	// thinkAnswer is the reply proper, passed through untouched.
	thinkAnswer
)

// thinkFilter removes a leading <think>…</think> block from a streamed reply.
//
// It works on fragments, because that is how a reply arrives and a tag can be
// split across any two of them. Text that might still be part of a tag is held
// back until the next fragment settles it, so the caller never sees half a
// tag, and never has a token it already forwarded taken back.
//
// Only a block that opens the reply is treated as reasoning. The same tag
// later on is the model writing about tags, and is left alone.
type thinkFilter struct {
	state thinkState
	held  string
}

// feed takes the next fragment of a reply and returns the part of it — plus
// anything held back earlier — that is known to be answer text.
func (f *thinkFilter) feed(fragment string) string {
	if f.state == thinkAnswer {
		return fragment
	}
	f.held += fragment

	if f.state == thinkUndecided {
		start := strings.TrimLeft(f.held, " \t\r\n")
		switch {
		case strings.HasPrefix(start, thinkOpen):
			f.state = thinkInside
			f.held = start[len(thinkOpen):]
		case strings.HasPrefix(thinkOpen, start):
			// Whitespace so far, or the tag only partly here: wait.
			return ""
		default:
			return f.release()
		}
	}

	if f.state == thinkInside {
		_, after, closed := strings.Cut(f.held, thinkClose)
		if !closed {
			// Reasoning is discarded as it comes; all that needs keeping is
			// a tail that could be the closing tag, cut off mid-way.
			f.held = f.held[len(f.held)-partialSuffix(f.held, thinkClose):]
			return ""
		}
		f.state = thinkJustClosed
		f.held = after
	}

	// thinkJustClosed: the answer starts at its first visible character.
	f.held = strings.TrimLeft(f.held, " \t\r\n")
	if f.held == "" {
		return ""
	}
	return f.release()
}

// flush is called when the reply ends, and returns text that was being held
// in case it became a tag and never did — a reply that is only "<", say.
// Reasoning that was never closed, and the whitespace after a block that was,
// are not answer text and are dropped.
func (f *thinkFilter) flush() string {
	if f.state != thinkUndecided {
		f.held = ""
		return ""
	}
	return f.release()
}

// release hands over everything held and passes the rest of the reply through.
func (f *thinkFilter) release() string {
	out := f.held
	f.held = ""
	f.state = thinkAnswer
	return out
}

// partialSuffix is the length of the longest proper prefix of tag that s ends
// with: how much of s has to be kept in case the next fragment completes it.
func partialSuffix(s, tag string) int {
	for n := min(len(s), len(tag)-1); n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}
