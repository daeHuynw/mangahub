package chat

import (
	"fmt"
	"testing"
)

// first returns the first message a fresh connection receives.
func (p *peer) first() Message {
	p.t.Helper()
	return p.next()
}

func texts(ms []Message) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Text
	}
	return out
}

// Somebody who connects later gets the room's recent messages first, oldest
// first, with the original sender and time, then the usual "joined" line.
func TestHistorySentOnConnect(t *testing.T) {
	s, url := startServer(t, nil)
	alice := dial(t, url, "alice")
	alice.expect("system", "alice joined")
	for _, txt := range []string{"one", "two", "three"} {
		alice.send(Message{Type: "chat", Text: txt})
		alice.expect("chat", txt)
	}

	bob := dial(t, url, "bob")
	h := bob.first()
	if h.Type != "history" || h.Room != DefaultRoom {
		t.Fatalf("first message = %+v, want history of %s", h, DefaultRoom)
	}
	if got := fmt.Sprint(texts(h.Messages)); got != "[one two three]" {
		t.Fatalf("history texts = %s, want [one two three]", got)
	}
	for _, m := range h.Messages {
		if m.Type != "chat" || m.From != "alice" || m.Room != DefaultRoom || m.At == "" {
			t.Fatalf("history entry %+v: want a full chat message from alice", m)
		}
	}
	bob.expect("system", "bob joined")
	waitMembers(t, s, DefaultRoom, 2)
}

// Joining another room sends that room's history; system lines are not kept.
func TestHistorySentOnJoin(t *testing.T) {
	_, url := startServer(t, nil)
	charlie := dial(t, url, "charlie")
	charlie.expect("system", "charlie joined")
	charlie.send(Message{Type: "join", Room: "one-piece"})
	charlie.expect("system", "charlie joined")
	charlie.send(Message{Type: "chat", Text: "spoiler"})
	charlie.expect("chat", "spoiler")
	charlie.send(Message{Type: "join", Room: "general"})
	charlie.expect("system", "charlie joined")

	alice := dial(t, url, "alice")
	alice.expect("system", "alice joined")
	alice.send(Message{Type: "join", Room: "one-piece"})
	h := alice.next()
	if h.Type != "history" || h.Room != "one-piece" {
		t.Fatalf("after join got %+v, want history of one-piece", h)
	}
	if len(h.Messages) != 1 || h.Messages[0].Text != "spoiler" || h.Messages[0].From != "charlie" {
		t.Fatalf("history = %+v, want only charlie's chat line", h.Messages)
	}
	alice.expect("system", "alice joined")
}

// A room nobody wrote in sends no history frame.
func TestNoHistoryForEmptyRoom(t *testing.T) {
	_, url := startServer(t, nil)
	alice := dial(t, url, "alice")
	if m := alice.first(); m.Type != "system" || m.Text != "alice joined" {
		t.Fatalf("first message = %+v, want the joined line", m)
	}
	alice.send(Message{Type: "join", Room: "naruto"})
	if m := alice.next(); m.Type != "system" || m.Text != "alice joined" {
		t.Fatalf("after joining an empty room got %+v", m)
	}
}

// Only the last HistorySize messages are kept.
func TestHistoryKeepsTheLastMessages(t *testing.T) {
	_, url := startServer(t, nil)
	alice := dial(t, url, "alice")
	alice.expect("system", "alice joined")
	total := HistorySize + 5
	for i := 0; i < total; i++ { // one at a time: the hub must stay ahead of alice's send buffer
		alice.send(Message{Type: "chat", Text: fmt.Sprintf("m%d", i)})
		alice.expect("chat", fmt.Sprintf("m%d", i))
	}

	bob := dial(t, url, "bob")
	h := bob.first()
	if h.Type != "history" || len(h.Messages) != HistorySize {
		t.Fatalf("got %s with %d messages, want history with %d", h.Type, len(h.Messages), HistorySize)
	}
	if h.Messages[0].Text != "m5" || h.Messages[HistorySize-1].Text != fmt.Sprintf("m%d", total-1) {
		t.Fatalf("history runs %s..%s, want m5..m%d", h.Messages[0].Text, h.Messages[HistorySize-1].Text, total-1)
	}
}

// Memory is bounded: past maxHistoryRooms rooms, the room that was quiet the
// longest loses its history.
func TestHistoryRoomsAreBounded(t *testing.T) {
	_, url := startServer(t, func(s *Server) { s.maxHistoryRooms = 2 })
	alice := dial(t, url, "alice")
	alice.expect("system", "alice joined")
	for _, room := range []string{"r1", "r2", "r3"} {
		alice.send(Message{Type: "join", Room: room})
		alice.expect("system", "alice joined")
		alice.send(Message{Type: "chat", Text: "in " + room})
		alice.expect("chat", "in "+room)
	}
	alice.send(Message{Type: "join", Room: "r1"})
	if m := alice.next(); m.Type != "system" {
		t.Fatalf("r1 should have been evicted, got %+v", m)
	}
	alice.send(Message{Type: "join", Room: "r2"})
	if m := alice.next(); m.Type != "history" || len(m.Messages) != 1 || m.Messages[0].Text != "in r2" {
		t.Fatalf("r2 history = %+v, want [in r2]", m)
	}
}
