package session

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/justin06lee/alpaca/internal/client"
)

func user(text string) client.Message {
	return client.Message{Role: client.RoleUser, Content: text}
}

func reply(text string) client.Message {
	return client.Message{Role: client.RoleAssistant, Content: text}
}

func contents(msgs []client.Message) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.Content)
	}
	return out
}

func wantMessages(t *testing.T, s *Session, want ...string) {
	t.Helper()
	got := contents(s.Messages)
	if len(got) != len(want) {
		t.Fatalf("messages = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("messages = %v, want %v", got, want)
		}
	}
}

// Editing a prompt keeps the old continuation as a sibling branch, and the
// variants can be walked in both directions.
func TestRebaseBranchesInsteadOfOverwriting(t *testing.T) {
	s := New("m", "srv")
	s.Append(user("u1"))
	s.Append(reply("a1"))
	s.Append(user("u2"))
	s.Append(reply("a2"))

	if !s.Rebase(2) {
		t.Fatal("Rebase(2) refused")
	}
	wantMessages(t, s, "u1", "a1")

	s.Append(user("u2-edited"))
	s.Append(reply("a2-edited"))
	wantMessages(t, s, "u1", "a1", "u2-edited", "a2-edited")

	if k, n := s.Variants(2); k != 2 || n != 2 {
		t.Fatalf("Variants(2) = %d/%d, want 2/2", k, n)
	}
	// The unbranched prefix stays plain.
	if k, n := s.Variants(0); k != 1 || n != 1 {
		t.Fatalf("Variants(0) = %d/%d, want 1/1", k, n)
	}

	if !s.SwitchVariant(2, -1) {
		t.Fatal("SwitchVariant(2, -1) refused")
	}
	wantMessages(t, s, "u1", "a1", "u2", "a2")
	if k, n := s.Variants(2); k != 1 || n != 2 {
		t.Fatalf("after switch, Variants(2) = %d/%d, want 1/2", k, n)
	}

	// Wrapping: +1 from the first variant lands back on the edit.
	if !s.SwitchVariant(2, 1) {
		t.Fatal("SwitchVariant(2, 1) refused")
	}
	wantMessages(t, s, "u1", "a1", "u2-edited", "a2-edited")
}

// Editing the very first prompt forks at the root.
func TestRebaseAtRootForksTheFirstMessage(t *testing.T) {
	s := New("m", "srv")
	s.Append(user("first"))
	s.Append(reply("hello"))

	s.Rebase(0)
	wantMessages(t, s)

	s.Append(user("first-edited"))
	s.Append(reply("hi again"))

	if k, n := s.Variants(0); k != 2 || n != 2 {
		t.Fatalf("Variants(0) = %d/%d, want 2/2", k, n)
	}
	s.SwitchVariant(0, 1)
	wantMessages(t, s, "first", "hello")
}

// Switching back to a branch resumes the sub-branch that was active there,
// not an arbitrary leaf.
func TestSwitchRemembersNestedSelections(t *testing.T) {
	s := New("m", "srv")
	s.Append(user("u1"))
	s.Append(reply("a1"))
	s.Append(user("u2"))
	s.Append(reply("a2"))

	// Fork at u2, then fork again deeper inside the new branch.
	s.Rebase(2)
	s.Append(user("u2b"))
	s.Append(reply("a2b"))
	s.Append(user("u3"))
	s.Append(reply("a3"))
	s.Rebase(4)
	s.Append(user("u3-edited"))
	s.Append(reply("a3-edited"))

	// Leave for the original branch and come back: the nested edit is still
	// the active continuation.
	s.SwitchVariant(2, 1)
	wantMessages(t, s, "u1", "a1", "u2", "a2")
	s.SwitchVariant(2, 1)
	wantMessages(t, s, "u1", "a1", "u2b", "a2b", "u3-edited", "a3-edited")
}

// A session recorded before branching existed gets a tree backfilled from its
// flat history the first time a tree operation touches it.
func TestPreTreeSessionsBackfill(t *testing.T) {
	s := New("m", "srv")
	s.Messages = []client.Message{user("old1"), reply("old2"), user("old3")}

	if !s.Rebase(2) {
		t.Fatal("Rebase on a pre-tree session refused")
	}
	wantMessages(t, s, "old1", "old2")
	s.Append(user("old3-edited"))
	if k, n := s.Variants(2); k != 2 || n != 2 {
		t.Fatalf("Variants(2) = %d/%d, want 2/2", k, n)
	}
	s.SwitchVariant(2, 1)
	wantMessages(t, s, "old1", "old2", "old3")
}

// Retry replaces the reply rather than branching it: the dropped reply leaves
// the tree, so regeneration never accumulates phantom variants.
func TestDropAfterLastUserPrunesTheTree(t *testing.T) {
	s := New("m", "srv")
	s.Append(user("u1"))
	s.Append(reply("a1"))

	if _, ok := s.DropAfterLastUser(); !ok {
		t.Fatal("DropAfterLastUser found nothing")
	}
	s.Append(reply("a1-regenerated"))

	if k, n := s.Variants(1); k != 1 || n != 1 {
		t.Fatalf("regenerated reply has variants %d/%d, want 1/1", k, n)
	}
	wantMessages(t, s, "u1", "a1-regenerated")
}

// Branches survive the trip through the session file.
func TestTreeSurvivesJSONRoundtrip(t *testing.T) {
	s := New("m", "srv")
	s.Append(user("u1"))
	s.Append(reply("a1"))
	s.Rebase(0)
	s.Append(user("u1-edited"))
	s.Append(reply("a1-edited"))

	data, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var loaded Session
	if err := json.Unmarshal(data, &loaded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if k, n := loaded.Variants(0); k != 2 || n != 2 {
		t.Fatalf("loaded Variants(0) = %d/%d, want 2/2", k, n)
	}
	loaded.SwitchVariant(0, 1)
	wantMessages(t, &loaded, "u1", "a1")
}

// Clear drops the branches with the messages.
func TestClearEmptiesTheTree(t *testing.T) {
	s := New("m", "srv")
	s.Append(user("u1"))
	s.Rebase(0)
	s.Append(user("u1b"))

	s.Clear()
	if len(s.Messages) != 0 || len(s.Tree) != 0 || len(s.Roots) != 0 || s.Head != "" {
		t.Fatalf("Clear left state behind: %+v", s)
	}
}

// ActivateNode brings an off-path node's branch back to life and reports where
// the node landed in the flat history.
func TestActivateNodeSwitchesThePath(t *testing.T) {
	s := New("m", "srv")
	s.Append(user("u1"))
	s.Append(reply("a1"))
	s.Rebase(0)
	s.Append(user("u1-edited"))

	// Find the original reply, now off-path.
	var target string
	s.Walk(func(n *Node, depth int, onPath bool) {
		if n.Msg.Content == "a1" {
			target = n.ID
		}
	})
	if target == "" {
		t.Fatal("original reply vanished from the tree")
	}

	idx := s.ActivateNode(target)
	if idx != 1 {
		t.Fatalf("ActivateNode index = %d, want 1", idx)
	}
	wantMessages(t, s, "u1", "a1")
}

// ---------------------------------------------------------------------------
// Damaged files
// ---------------------------------------------------------------------------

// reload sends a session through the store, the way a damaged file reaches
// the interface: written (here by Save, which does not judge) and loaded back.
func reload(t *testing.T, store *Store, s *Session) *Session {
	t.Helper()
	if err := store.Save(s); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := store.Load(s.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return loaded
}

// exercise runs the operations the interface performs on a loaded session.
// Each of them used to panic or hang on one damaged shape or another.
func exercise(t *testing.T, s *Session) {
	t.Helper()
	s.Variants(0)
	s.Variants(len(s.Messages) - 1)
	s.SwitchVariant(0, 1)
	s.Walk(func(*Node, int, bool) {})
	want := len(s.Messages)
	if _, ok := s.DropAfterLastUser(); !ok {
		t.Fatal("DropAfterLastUser found no prompt")
	}
	s.Append(reply("regenerated"))
	if len(s.Messages) != want {
		t.Fatalf("retry left %d messages, want %d: %v", len(s.Messages), want, contents(s.Messages))
	}
	if ids := s.path(); len(ids) != len(s.Messages) {
		t.Fatalf("tree path has %d nodes for %d messages", len(ids), len(s.Messages))
	}
}

// A sound tree is none of repair's business: branches, selections, and the
// summaries cached on the nodes all come back exactly as they were saved.
func TestLoadLeavesAConsistentTreeUntouched(t *testing.T) {
	store := newTestStore(t)

	s := New("m", "srv")
	s.Append(user("u1"))
	s.Append(reply("a1"))
	s.Append(user("u2"))
	s.Append(reply("a2"))
	s.Rebase(2)
	s.Append(user("u2-edited"))
	s.Append(reply("a2-edited"))
	s.Rebase(0)
	s.Append(user("u1-edited"))
	s.Append(reply("a1-edited"))
	s.SwitchVariant(0, 1) // back to the first root, with its fork below
	for _, node := range s.Tree {
		node.Sum = "summary of " + node.Msg.Content
	}

	loaded := reload(t, store, s)

	if !reflect.DeepEqual(loaded.Tree, s.Tree) {
		t.Errorf("tree changed across a load:\n got %+v\nwant %+v", loaded.Tree, s.Tree)
	}
	if !reflect.DeepEqual(loaded.Roots, s.Roots) || loaded.RootSel != s.RootSel || loaded.Head != s.Head {
		t.Errorf("roots/selection/head changed: %v %q %q, want %v %q %q",
			loaded.Roots, loaded.RootSel, loaded.Head, s.Roots, s.RootSel, s.Head)
	}
	wantMessages(t, loaded, "u1", "a1", "u2-edited", "a2-edited")
	if k, n := loaded.Variants(2); k != 2 || n != 2 {
		t.Errorf("Variants(2) = %d/%d after a load, want 2/2", k, n)
	}
}

// A JSON null where a node should be — a truncated merge, a careless edit —
// used to be dereferenced by the first branch operation.
func TestLoadDropsNilNodes(t *testing.T) {
	store := newTestStore(t)

	// A stray null beside an otherwise sound tree: only the null goes.
	s := New("m", "srv")
	s.Append(user("u1"))
	s.Append(reply("a1"))
	s.Rebase(0)
	s.Append(user("u1-edited"))
	s.Append(reply("a1-edited"))
	s.Tree["ghost"] = nil

	loaded := reload(t, store, s)
	if _, ok := loaded.Tree["ghost"]; ok {
		t.Error("the nil node survived the load")
	}
	if k, n := loaded.Variants(0); k != 2 || n != 2 {
		t.Errorf("Variants(0) = %d/%d, want the branch kept (2/2)", k, n)
	}
	exercise(t, loaded)

	// A null on the active path leaves a tree that no longer spells the
	// conversation, so it is rebuilt from the messages.
	s = New("m", "srv")
	s.Append(user("u1"))
	s.Append(reply("a1"))
	s.Tree[s.Head] = nil

	loaded = reload(t, store, s)
	if len(loaded.Tree) != 0 {
		t.Errorf("a tree with a hole in its path was kept: %+v", loaded.Tree)
	}
	wantMessages(t, loaded, "u1", "a1")
	exercise(t, loaded)
}

// A tree whose active path is shorter than the message list — messages added
// by hand, or by something that knew nothing of the tree — used to index out
// of range on the first retry.
func TestLoadRebuildsATreeThatDisagreesWithMessages(t *testing.T) {
	store := newTestStore(t)

	s := New("m", "srv")
	s.Append(user("u1"))
	s.Append(reply("a1"))
	// Two more messages the tree never heard about.
	s.Messages = append(s.Messages, user("u2"), reply("a2"))

	loaded := reload(t, store, s)
	wantMessages(t, loaded, "u1", "a1", "u2", "a2")

	prompt, ok := loaded.DropAfterLastUser()
	if !ok || prompt.Content != "u2" {
		t.Fatalf("DropAfterLastUser = %+v, %v; want the last prompt", prompt, ok)
	}
	loaded.Append(reply("a2-regenerated"))
	wantMessages(t, loaded, "u1", "a1", "u2", "a2-regenerated")
	if ids := loaded.path(); len(ids) != 4 {
		t.Errorf("rebuilt tree path has %d nodes, want 4", len(ids))
	}

	// Same length, different words: the tree describes some other chat.
	s = New("m", "srv")
	s.Append(user("u1"))
	s.Append(reply("a1"))
	s.Messages[1].Content = "edited by hand"

	loaded = reload(t, store, s)
	wantMessages(t, loaded, "u1", "edited by hand")
	if len(loaded.Tree) != 0 {
		t.Errorf("a tree with different text than the messages was kept")
	}
	exercise(t, loaded)
}

// Parent links that loop made every walk to the root spin forever. The loop
// here even spells the messages correctly for as far as a bounded walk goes,
// so only checking the structure catches it.
func TestLoadRebuildsATreeWithAParentCycle(t *testing.T) {
	store := newTestStore(t)

	s := New("m", "srv")
	s.Messages = []client.Message{user("u1"), reply("a1")}
	s.Tree = map[string]*Node{
		"a": {ID: "a", Parent: "b", Msg: user("u1"), Children: []string{"b"}, Sel: "b"},
		"b": {ID: "b", Parent: "a", Msg: reply("a1"), Children: []string{"a"}, Sel: "a"},
	}
	s.Roots = []string{"a"}
	s.RootSel = "a"
	s.Head = "b"

	// The walk itself is bounded, load or no load.
	if got := len(s.path()); got > len(s.Tree) {
		t.Fatalf("path() returned %d nodes from a %d-node tree", got, len(s.Tree))
	}

	loaded := reload(t, store, s)
	if len(loaded.Tree) != 0 || len(loaded.Roots) != 0 || loaded.Head != "" {
		t.Errorf("a cyclic tree was kept: %+v", loaded)
	}
	wantMessages(t, loaded, "u1", "a1")
	exercise(t, loaded)
}

// Links that do not agree in both directions — a child listed under a parent
// it does not name, an ID that is not in the tree — are the other ways a walk
// goes wrong.
func TestLoadRebuildsATreeWithBrokenLinks(t *testing.T) {
	store := newTestStore(t)

	damage := map[string]func(s *Session){
		"dangling child": func(s *Session) {
			head := s.Tree[s.Head]
			head.Children = append(head.Children, "missing")
		},
		"child claimed twice": func(s *Session) {
			root := s.Tree[s.Roots[0]]
			root.Children = append(root.Children, root.Children[0])
		},
		"root with a parent": func(s *Session) {
			s.Tree[s.Roots[0]].Parent = s.Head
		},
		"head outside the tree": func(s *Session) {
			s.Head = "missing"
		},
		"stale roots, empty tree": func(s *Session) {
			s.Tree = map[string]*Node{}
		},
	}
	for name, breakIt := range damage {
		t.Run(name, func(t *testing.T) {
			s := New("m", "srv")
			s.Append(user("u1"))
			s.Append(reply("a1"))
			breakIt(s)

			loaded := reload(t, store, s)
			if len(loaded.Tree) != 0 || len(loaded.Roots) != 0 || loaded.RootSel != "" || loaded.Head != "" {
				t.Errorf("damaged tree was kept: tree=%v roots=%v sel=%q head=%q",
					loaded.Tree, loaded.Roots, loaded.RootSel, loaded.Head)
			}
			wantMessages(t, loaded, "u1", "a1")
			exercise(t, loaded)
		})
	}
}
