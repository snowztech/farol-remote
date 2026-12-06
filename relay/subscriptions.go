package main

import (
	"bytes"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	_ "modernc.org/sqlite"
)

// A phone subscribes to its Mac's notifications here, not with the Mac, so it can stop them while the Mac is off.
// The Mac pushes by the subscription's id and never learns the token. This is all the relay keeps: who may be
// notified for a room, never what a notification says.
type subscriptions struct {
	db *sql.DB
}

type subscription struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Token   string `json:"token"`
	Sandbox bool   `json:"sandbox"`
}

const (
	// Eight phones, each with a token for notifications, one to start a Live Activity and one for the Live Activity it shows.
	maxSubscriptions = 32
	// Across all rooms, so someone making up rooms cannot fill the disk. About 60 MB, for tens of thousands of phones.
	maxStored = 200_000
	// What one phone connection may save or remove in a minute. A phone renews its three kinds once per connection,
	// and a new Live Activity brings a new token now and then.
	subscribesPerMinute = 12
	// A phone renews its subscriptions on every connection. One unused this long belongs to a phone that is gone.
	unusedFor = 90 * 24 * time.Hour
)

// Notifications, starting a Live Activity, and updating the one a phone shows each come with their own token from Apple.
var subscriptionKinds = map[string]bool{"alert": true, "start": true, "activity": true}

// The phone makes the id, at random, so only it and the Mac it tells know it.
var subscriptionID = regexp.MustCompile(`^[0-9a-f]{32}$`)

var errNotASubscription = errors.New("not a subscription this relay keeps")

func openSubscriptions(path string) (*subscriptions, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// One connection: SQLite writes one at a time anyway, and ":memory:" is a new database on each connection.
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		PRAGMA journal_mode = WAL;
		CREATE TABLE IF NOT EXISTS subscriptions (
			room TEXT NOT NULL, id TEXT NOT NULL, kind TEXT NOT NULL, token TEXT NOT NULL, sandbox INTEGER NOT NULL,
			used INTEGER NOT NULL, PRIMARY KEY (room, id)
		)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &subscriptions{db: db}, nil
}

// put saves a subscription, or renews it with what the phone says now, since Apple can hand it a new token.
func (s *subscriptions) put(room string, message []byte) (string, error) {
	var sub subscription
	if json.Unmarshal(message, &sub) != nil || !subscriptionID.MatchString(sub.ID) || !subscriptionKinds[sub.Kind] {
		return "", errNotASubscription
	}
	if !validToken(sub.Token) {
		return "", errNotASubscription
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var inRoom, stored int
	var renewing bool
	err = tx.QueryRow(`SELECT (SELECT count(*) FROM subscriptions WHERE room = ?1 AND id != ?2),
		(SELECT count(*) FROM subscriptions), EXISTS (SELECT 1 FROM subscriptions WHERE room = ?1 AND id = ?2)`, room, sub.ID).
		Scan(&inRoom, &stored, &renewing)
	if err != nil {
		return "", err
	}
	if inRoom >= maxSubscriptions || (!renewing && stored >= maxStored) {
		return "", errors.New("no room for another subscription")
	}
	_, err = tx.Exec(`INSERT INTO subscriptions (room, id, kind, token, sandbox, used) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (room, id) DO UPDATE SET kind = excluded.kind, token = excluded.token, sandbox = excluded.sandbox, used = excluded.used`,
		room, sub.ID, sub.Kind, sub.Token, sub.Sandbox, time.Now().Unix())
	if err != nil {
		return "", err
	}
	return sub.ID, tx.Commit()
}

func (s *subscriptions) remove(room, id string) error {
	if !subscriptionID.MatchString(id) {
		return errNotASubscription
	}
	_, err := s.db.Exec(`DELETE FROM subscriptions WHERE room = ? AND id = ?`, room, id)
	return err
}

// find looks up who a Mac wants notified. Nothing found means the phone unsubscribed, or was never there.
func (s *subscriptions) find(room, id string) (subscription, bool, error) {
	sub := subscription{ID: id}
	err := s.db.QueryRow(`SELECT kind, token, sandbox FROM subscriptions WHERE room = ? AND id = ?`, room, id).
		Scan(&sub.Kind, &sub.Token, &sub.Sandbox)
	if errors.Is(err, sql.ErrNoRows) {
		return sub, false, nil
	}
	return sub, err == nil, err
}

// prune drops what no phone renewed in a long time, every so often.
func (s *subscriptions) prune(every time.Duration) {
	for range time.Tick(every) {
		s.db.Exec(`DELETE FROM subscriptions WHERE used < ?`, time.Now().Add(-unusedFor).Unix())
	}
}

// validToken takes what Apple or Firebase gave a phone, in the hex the push frames already carry it in.
func validToken(token string) bool {
	if deviceToken.MatchString(token) {
		return true
	}
	raw, err := hex.DecodeString(token)
	return err == nil && len(token) <= 16384 && bytes.HasPrefix(raw, []byte(fcmTokenPrefix))
}
