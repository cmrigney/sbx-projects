package store

import (
	"database/sql"
	"errors"
)

// The assistant's conversation is kept as JSON the assistant package reads
// and writes. The TUI and the API share it through the database: whichever
// runs the assistant writes changes, each with a higher revision, and the
// other reads what is new. Commands go the other way.

// AssistantItem is one entry of the conversation.
type AssistantItem struct {
	Seq  int64
	Data string
}

// AssistantCommand is something asked of the assistant.
type AssistantCommand struct {
	ID   int64
	Data string
}

// AssistantState returns the assistant's state and its revision, which is
// zero before anything was saved.
func (s *Store) AssistantState() (rev int64, data string, err error) {
	err = s.db.QueryRow(`SELECT rev, data FROM assistant WHERE id = 1`).Scan(&rev, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	return rev, data, err
}

// AssistantItems returns the entries changed after a revision, in order.
func (s *Store) AssistantItems(after int64) ([]AssistantItem, error) {
	rows, err := s.db.Query(`SELECT seq, data FROM assistant_items WHERE rev > ? ORDER BY seq`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AssistantItem
	for rows.Next() {
		var it AssistantItem
		if err := rows.Scan(&it.Seq, &it.Data); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// SaveAssistant writes the state and the entries that changed as one
// revision. clear drops every other entry and all images first, for a new
// conversation.
func (s *Store) SaveAssistant(rev int64, data string, items []AssistantItem, clear bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if clear {
		if _, err := tx.Exec(`DELETE FROM assistant_items; DELETE FROM assistant_images`); err != nil {
			return err
		}
	}
	for _, it := range items {
		if _, err := tx.Exec(`INSERT INTO assistant_items (seq, rev, data) VALUES (?, ?, ?)
			ON CONFLICT(seq) DO UPDATE SET rev = excluded.rev, data = excluded.data`, it.Seq, rev, it.Data); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO assistant (id, rev, data) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET rev = excluded.rev, data = excluded.data`, rev, data); err != nil {
		return err
	}
	return tx.Commit()
}

// AddAssistantImage keeps an image shown in the conversation and returns its
// ID, which is never used again. The oldest images make room when they all
// take more than keep bytes.
func (s *Store) AddAssistantImage(ctype string, data []byte, keep int64) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO assistant_images (type, data) VALUES (?, ?)`, ctype, data)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_images WHERE id <> ? AND id IN (
		SELECT id FROM (SELECT id, SUM(LENGTH(data)) OVER (ORDER BY id DESC) AS total FROM assistant_images) WHERE total > ?)`, id, keep); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// AssistantImage returns an image and its content type. One that isn't kept
// gives sql.ErrNoRows.
func (s *Store) AssistantImage(id int64) (ctype string, data []byte, err error) {
	err = s.db.QueryRow(`SELECT type, data FROM assistant_images WHERE id = ?`, id).Scan(&ctype, &data)
	return ctype, data, err
}

func (s *Store) AddAssistantCommand(data string) error {
	_, err := s.db.Exec(`INSERT INTO assistant_commands (data) VALUES (?)`, data)
	return err
}

// HasAssistantCommands says whether any command waits to be taken.
func (s *Store) HasAssistantCommands() (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM assistant_commands)`).Scan(&n)
	return n == 1, err
}

// TakeAssistantCommands removes and returns the waiting commands, oldest
// first.
func (s *Store) TakeAssistantCommands() ([]AssistantCommand, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, data FROM assistant_commands ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var out []AssistantCommand
	for rows.Next() {
		var c AssistantCommand
		if err := rows.Scan(&c.ID, &c.Data); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_commands WHERE id <= ?`, out[len(out)-1].ID); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}
