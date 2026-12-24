package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cmrigney/sbx-projects/internal/core"
	"github.com/cmrigney/sbx-projects/internal/sbx"
	"github.com/cmrigney/sbx-projects/internal/store"
)

// Variables so tests need not wait.
var (
	tickEvery = 250 * time.Millisecond
	// flushEvery groups the words of a streamed reply.
	flushEvery = 120 * time.Millisecond
	// cancelWait is how long the agent has to stop when asked.
	cancelWait = 10 * time.Second
)

// Options set up a Service.
type Options struct {
	Store   *store.Store
	Backend sbx.Backend
	Tools   Toolbox
	// LockPath is a file whose lock says which process runs the agent.
	// Empty for a store no other process can open.
	LockPath string
	// Patience is how long to leave a message for another process to take
	// before running the agent here. The TUI waits a little, so that a
	// running API server, which outlives it, answers when there is one.
	Patience time.Duration
	// IdleAfter is how long the agent stays connected with nothing to do.
	IdleAfter time.Duration
	// Kits are the kits the sandbox is made with; nil is DefaultKits.
	Kits []string
}

// saved is what the store keeps besides the items.
type saved struct {
	State
	// Session is the agent's ID for the conversation.
	Session string `json:"session,omitempty"`
	// Started are the sandboxes the assistant has started, and when each
	// was created.
	Started map[string]int64 `json:"startedAt,omitempty"`
	// Next is the ID the next item gets.
	Next int64 `json:"next"`
}

type command struct {
	Kind    string  `json:"kind"`
	Text    string  `json:"text,omitempty"`
	Viewing Viewing `json:"viewing,omitzero"`
	Item    int64   `json:"item,omitempty"`
	Option  string  `json:"option,omitempty"`
	Model   *string `json:"model,omitempty"`
	Limit   *int    `json:"limit,omitempty"`
	Files   Upload  `json:"files,omitzero"`
}

// Service is the chat, as one process sees it.
type Service struct {
	o    Options
	kick chan struct{}

	mu    sync.Mutex
	rev   int64
	s     saved
	items []Item
	subs  map[chan Event]struct{}

	// The rest is used only while this process runs the agent.
	owner bool
	lock  *os.File
	link  *link
	turn  *turn
	queue []command
	asks  map[int64]chan string
	// cards are sandboxes for tool calls the agent hasn't reported yet.
	cards     map[string]string
	dirty     map[int64]bool
	unsaved   bool
	cleared   bool
	flushing  bool
	pendingAt time.Time
	idleAt    time.Time
}

func New(o Options) (*Service, error) {
	if o.Kits == nil {
		o.Kits = DefaultKits
	}
	if o.IdleAfter == 0 {
		o.IdleAfter = 10 * time.Minute
	}
	s := &Service{o: o, kick: make(chan struct{}, 1), subs: map[chan Event]struct{}{}, asks: map[int64]chan string{},
		cards: map[string]string{}, dirty: map[int64]bool{}}
	s.s = saved{State: fill(State{}), Next: 1}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s, s.refresh()
}

func fill(st State) State {
	st.Status = cmp.Or(st.Status, StatusIdle)
	st.Limit = cmp.Or(st.Limit, DefaultLimit)
	st.Chat = cmp.Or(st.Chat, 1)
	st.Sandbox = SandboxName
	if len(st.Models) == 0 {
		// The adapter knows these by the same names.
		for _, m := range core.ClaudeModels {
			if m.ID != "" {
				st.Models = append(st.Models, Option{ID: m.ID, Label: m.Label})
			}
		}
	}
	return st
}

// Run keeps up with the store and runs the agent when it's this process's
// turn to, until ctx is done.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		s.tick()
		select {
		case <-ctx.Done():
			s.shutdown()
			return
		case <-t.C:
		case <-s.kick:
		}
	}
}

func (s *Service) tick() {
	s.mu.Lock()
	owner := s.owner
	if !owner {
		if err := s.refresh(); err != nil {
			slog.Warn("assistant: read the chat", "err", err)
			s.mu.Unlock()
			return
		}
		waiting, _ := s.o.Store.HasAssistantCommands()
		switch {
		case !waiting:
			s.pendingAt = time.Time{}
		case s.pendingAt.IsZero():
			s.pendingAt = time.Now()
		}
		due := waiting && time.Since(s.pendingAt) >= s.o.Patience
		// Busy with no one holding the lock means the process that ran the
		// agent has gone.
		if (due || s.s.Status != StatusIdle) && s.acquire() {
			owner = true
		}
	}
	s.mu.Unlock()
	if !owner {
		return
	}
	cmds, err := s.o.Store.TakeAssistantCommands()
	if err != nil {
		slog.Warn("assistant: read commands", "err", err)
	}
	for _, c := range cmds {
		var cmd command
		if json.Unmarshal([]byte(c.Data), &cmd) == nil {
			s.handle(cmd)
		}
	}
	s.mu.Lock()
	idle := s.turn == nil && time.Since(s.idleAt) > s.o.IdleAfter
	s.mu.Unlock()
	if idle {
		s.release()
	}
}

// acquire makes this process the one that runs the agent. Callers hold s.mu.
func (s *Service) acquire() bool {
	if s.o.LockPath != "" {
		f, err := tryLock(s.o.LockPath)
		if err != nil {
			slog.Warn("assistant: take the lock", "err", err)
		}
		if f == nil {
			return false
		}
		s.lock = f
	}
	// The last owner may have written since the refresh before this.
	if err := s.refresh(); err != nil {
		slog.Warn("assistant: read the chat", "err", err)
	}
	s.owner, s.idleAt = true, time.Now()
	if s.s.Status != StatusIdle {
		s.interrupted()
		s.flush()
	}
	return true
}

// interrupted settles a turn that ended without the agent. Callers hold s.mu.
func (s *Service) interrupted() {
	s.settle()
	s.add(Item{Kind: KindNotice, Text: "This was cut short when sbx-projects closed. Send a message to carry on."})
	s.s.Status, s.s.Detail = StatusIdle, ""
	s.unsaved = true
}

// settle closes tools and questions left open. Callers hold s.mu.
func (s *Service) settle() {
	for i := range s.items {
		switch it := &s.items[i]; {
		case it.Kind == KindTool && it.Status == ToolRunning:
			it.Status = ToolFailed
			s.dirty[it.ID] = true
		case it.Kind == KindAsk && it.Answer == "":
			it.Answer = "Not answered"
			s.dirty[it.ID] = true
		}
	}
}

// release lets another process run the agent.
func (s *Service) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flush()
	s.disconnect()
	if s.lock != nil {
		s.lock.Close()
		s.lock = nil
	}
	s.owner = false
}

func (s *Service) shutdown() {
	s.mu.Lock()
	owner := s.owner
	s.mu.Unlock()
	if !owner {
		return
	}
	if s.stopTurn() {
		s.mu.Lock()
		s.interrupted()
		s.mu.Unlock()
	}
	s.release()
}

// refresh reads what another process wrote. Callers hold s.mu.
func (s *Service) refresh() error {
	rev, data, err := s.o.Store.AssistantState()
	if err != nil || rev == s.rev || data == "" {
		return err
	}
	var next saved
	if err := json.Unmarshal([]byte(data), &next); err != nil {
		return err
	}
	next.State = fill(next.State)
	after, fresh := s.rev, next.Chat != s.s.Chat
	if fresh {
		after = 0
	}
	rows, err := s.o.Store.AssistantItems(after)
	if err != nil {
		return err
	}
	if fresh {
		s.items = nil
	}
	var changed []Item
	for _, r := range rows {
		var it Item
		if json.Unmarshal([]byte(r.Data), &it) == nil {
			changed = append(changed, it)
			s.put(it)
		}
	}
	s.rev, s.s = rev, next
	if fresh {
		s.broadcast(s.snapshot())
	} else {
		s.broadcast(Event{Type: "change", State: s.s.State, Items: orEmpty(changed)})
	}
	return nil
}

// put adds an item or replaces the one with its ID. Callers hold s.mu.
func (s *Service) put(it Item) {
	i, ok := slices.BinarySearchFunc(s.items, it.ID, func(a Item, id int64) int { return cmp.Compare(a.ID, id) })
	if ok {
		s.items[i] = it
	} else {
		s.items = slices.Insert(s.items, i, it)
	}
}

// add appends an item and returns its ID. Callers hold s.mu.
func (s *Service) add(it Item) int64 {
	it.ID, it.At = s.s.Next, time.Now().Unix()
	s.s.Next++
	s.items = append(s.items, it)
	s.touch(it.ID)
	return it.ID
}

// touch marks an item changed. Callers hold s.mu.
func (s *Service) touch(id int64) {
	s.dirty[id] = true
	s.soon()
}

// item finds one by ID. Callers hold s.mu.
func (s *Service) item(id int64) *Item {
	i, ok := slices.BinarySearchFunc(s.items, id, func(a Item, id int64) int { return cmp.Compare(a.ID, id) })
	if !ok {
		return nil
	}
	return &s.items[i]
}

// soon saves and sends the changes shortly, with any others made until
// then. Callers hold s.mu.
func (s *Service) soon() {
	s.unsaved = true
	if s.flushing {
		return
	}
	s.flushing = true
	time.AfterFunc(flushEvery, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.flushing = false
		s.flush()
	})
}

// flush saves and sends the changes now. Callers hold s.mu.
func (s *Service) flush() {
	if !s.owner || !s.unsaved {
		return
	}
	changed := []Item{}
	var rows []store.AssistantItem
	for _, it := range s.items {
		if s.dirty[it.ID] {
			b, _ := json.Marshal(it)
			changed = append(changed, it)
			rows = append(rows, store.AssistantItem{Seq: it.ID, Data: string(b)})
		}
	}
	b, _ := json.Marshal(s.s)
	if err := s.o.Store.SaveAssistant(s.rev+1, string(b), rows, s.cleared); err != nil {
		// The changes stay marked and go with the next ones.
		slog.Warn("assistant: save the chat", "err", err)
		return
	}
	s.rev++
	if s.cleared {
		s.broadcast(s.snapshot())
	} else {
		s.broadcast(Event{Type: "change", State: s.s.State, Items: changed})
	}
	clear(s.dirty)
	s.unsaved, s.cleared = false, false
}

func (s *Service) snapshot() Event {
	return Event{Type: "snapshot", State: s.s.State, Items: orEmpty(slices.Clone(s.items))}
}

func orEmpty(items []Item) []Item {
	if items == nil {
		return []Item{}
	}
	return items
}

// broadcast sends an event to every subscriber. One that has fallen behind
// is dropped, and starts again from a snapshot. Callers hold s.mu.
func (s *Service) broadcast(ev Event) {
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
			delete(s.subs, ch)
			close(ch)
		}
	}
}

// Snapshot is the whole chat.
func (s *Service) Snapshot() Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot()
}

// Subscribe returns the chat's changes, starting with a snapshot. The
// channel closes when the subscriber falls behind. cancel ends it.
func (s *Service) Subscribe() (events <-chan Event, cancel func()) {
	ch := make(chan Event, 64)
	s.mu.Lock()
	ch <- s.snapshot()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := s.subs[ch]; ok {
			delete(s.subs, ch)
			close(ch)
		}
	}
}

// ErrEmpty refuses a message with nothing in it.
var ErrEmpty = errors.New("The message is empty")

// ErrLimit refuses a limit out of range.
var ErrLimit = errors.New("The assistant can run from 1 to 20 sandboxes at once")

func (s *Service) command(c command) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := s.o.Store.AddAssistantCommand(string(b)); err != nil {
		return err
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
	return nil
}

// Send says something to the assistant. While it works on something else,
// the message waits its turn.
func (s *Service) Send(text string, v Viewing, up Upload) error {
	if text = strings.TrimSpace(text); text == "" && len(up.Names) == 0 {
		return ErrEmpty
	}
	return s.command(command{Kind: "send", Text: text, Viewing: v, Files: up})
}

// Cancel stops what the assistant is doing, and drops messages that wait.
func (s *Service) Cancel() error { return s.command(command{Kind: "cancel"}) }

// Answer picks an option of an ask.
func (s *Service) Answer(item int64, option string) error {
	return s.command(command{Kind: "answer", Item: item, Option: option})
}

// NewChat starts over. The assistant's sandbox and its files stay.
func (s *Service) NewChat() error { return s.command(command{Kind: "new"}) }

// Configure changes the settings that aren't nil.
func (s *Service) Configure(model *string, limit *int) error {
	if limit != nil && (*limit < 1 || *limit > MaxLimit) {
		return ErrLimit
	}
	return s.command(command{Kind: "settings", Model: model, Limit: limit})
}

// dropQueue forgets the messages that wait. Callers hold s.mu.
func (s *Service) dropQueue() {
	for _, c := range s.queue {
		c.Files.Remove()
	}
	s.queue = nil
}

// handle carries out a command. Only Run's goroutine calls it.
func (s *Service) handle(c command) {
	var files []File
	switch c.Kind {
	case "send":
		files = s.keepFiles(c.Files)
	case "new":
		s.stopTurn()
	case "cancel":
		s.cancelTurn()
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch c.Kind {
	case "send":
		c.Item = s.add(Item{Kind: KindUser, Text: c.Text, Files: files})
		if s.turn != nil {
			s.queue = append(s.queue, c)
		} else {
			s.start(c)
		}
	case "answer":
		if ch := s.asks[c.Item]; ch != nil {
			select {
			case ch <- c.Option:
			default:
			}
		}
	case "new":
		s.disconnect()
		s.items = nil
		s.dropQueue()
		clear(s.dirty)
		s.s.Chat++
		s.s.Session, s.s.Title, s.s.Status, s.s.Detail = "", "", StatusIdle, ""
		s.unsaved, s.cleared = true, true
	case "settings":
		if c.Limit != nil {
			s.s.Limit = *c.Limit
		}
		if c.Model != nil && *c.Model != s.s.Model {
			s.s.Model = *c.Model
			if l := s.link; l != nil {
				go l.setModel(*c.Model)
			}
		}
		s.unsaved = true
	}
	s.flush()
}
