package store

import (
	"database/sql"
	"errors"
	"testing"
)

func TestAssistantImagesMakeRoom(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	add := func(n int) int64 {
		t.Helper()
		id, err := st.AddAssistantImage("image/png", make([]byte, n), 100)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	kept := func(id int64) bool {
		_, _, err := st.AssistantImage(id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return err == nil
	}
	a, b, c := add(40), add(40), add(40)
	if kept(a) || !kept(b) || !kept(c) {
		t.Fatal("the oldest should have made room")
	}
	// One over the limit on its own is still shown.
	d := add(200)
	if !kept(d) || kept(c) {
		t.Fatal("the newest should be the only one")
	}
	if err := st.SaveAssistant(1, "{}", nil, true); err != nil {
		t.Fatal(err)
	}
	if kept(d) {
		t.Fatal("clearing the chat left a picture")
	}
	if e := add(1); e <= d {
		t.Fatalf("ID %d was used again after %d", e, d)
	}
}
