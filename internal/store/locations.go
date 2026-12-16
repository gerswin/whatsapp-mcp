package store

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Location is a shared location pin or a live location, with its coordinates
// kept as numbers so they can be listed and mapped. A live location keeps the
// position of its most recent update; SentAt stays the moment it was shared.
type Location struct {
	ChatJID    string
	MessageID  string
	SenderJID  string
	SenderName string
	FromMe     bool
	Live       bool
	Latitude   float64
	Longitude  float64
	Name       string
	Address    string
	Caption    string
	AccuracyM  uint32
	SpeedMps   float32
	Heading    uint32
	Sequence   int64
	SentAt     time.Time
	UpdatedAt  time.Time
	// Updates counts the positions received for this location: 1 for a pin,
	// more when a live location kept reporting.
	Updates int
}

// LocationQuery narrows Locations. The zero value lists every location of the
// account, most recently updated first, up to 50.
type LocationQuery struct {
	ChatJID         string
	Since           time.Time
	LiveOnly        bool
	LatestPerSender bool
	Limit           int
}

const locationsSchema = `
CREATE TABLE IF NOT EXISTS locations (
	account     TEXT NOT NULL,
	chat_jid    TEXT NOT NULL,
	message_id  TEXT NOT NULL,
	sender_jid  TEXT NOT NULL DEFAULT '',
	sender_name TEXT NOT NULL DEFAULT '',
	from_me     INTEGER NOT NULL DEFAULT 0,
	live        INTEGER NOT NULL DEFAULT 0,
	latitude    REAL NOT NULL,
	longitude   REAL NOT NULL,
	name        TEXT NOT NULL DEFAULT '',
	address     TEXT NOT NULL DEFAULT '',
	caption     TEXT NOT NULL DEFAULT '',
	accuracy_m  INTEGER NOT NULL DEFAULT 0,
	speed_mps   REAL NOT NULL DEFAULT 0,
	heading     INTEGER NOT NULL DEFAULT 0,
	sequence    INTEGER NOT NULL DEFAULT 0,
	sent_at     INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL,
	updates     INTEGER NOT NULL DEFAULT 1,
	PRIMARY KEY (account, chat_jid, message_id)
);
CREATE INDEX IF NOT EXISTS idx_locations_updated ON locations (account, updated_at);
`

// SetLocation stores a location, or moves an existing live location to a
// newer position. Updates older than the stored position are ignored, so a
// late or replayed update never moves the pin back.
func (s *Store) SetLocation(account string, l Location) error {
	if l.ChatJID == "" || l.MessageID == "" {
		return nil
	}
	if l.UpdatedAt.IsZero() {
		l.UpdatedAt = l.SentAt
	}
	_, err := s.db.Exec(`INSERT INTO locations (account, chat_jid, message_id, sender_jid, sender_name, from_me, live,
			latitude, longitude, name, address, caption, accuracy_m, speed_mps, heading, sequence, sent_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (account, chat_jid, message_id) DO UPDATE SET
			latitude = excluded.latitude, longitude = excluded.longitude,
			accuracy_m = excluded.accuracy_m, speed_mps = excluded.speed_mps, heading = excluded.heading,
			sequence = excluded.sequence, updated_at = excluded.updated_at,
			caption = CASE WHEN excluded.caption != '' THEN excluded.caption ELSE locations.caption END,
			updates = locations.updates + 1
		WHERE excluded.updated_at > locations.updated_at`,
		account, l.ChatJID, l.MessageID, l.SenderJID, l.SenderName, l.FromMe, l.Live,
		l.Latitude, l.Longitude, l.Name, l.Address, l.Caption, l.AccuracyM, l.SpeedMps, l.Heading, l.Sequence,
		l.SentAt.UnixMilli(), l.UpdatedAt.UnixMilli())
	return err
}

// Locations lists the stored locations of an account, most recently updated
// first.
func (s *Store) Locations(account string, q LocationQuery) ([]Location, error) {
	where := []string{"account = ?"}
	args := []any{account}
	if q.ChatJID != "" {
		where = append(where, "chat_jid = ?")
		args = append(args, q.ChatJID)
	}
	if !q.Since.IsZero() {
		where = append(where, "updated_at >= ?")
		args = append(args, q.Since.UnixMilli())
	}
	if q.LiveOnly {
		where = append(where, "live = 1")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}

	const cols = `chat_jid, message_id, sender_jid, sender_name, from_me, live, latitude, longitude, name, address,
		caption, accuracy_m, speed_mps, heading, sequence, sent_at, updated_at, updates`
	query := `SELECT ` + cols + ` FROM locations WHERE ` + strings.Join(where, " AND ")
	if q.LatestPerSender {
		// One row per person: their most recently updated location in any chat.
		query = `SELECT ` + cols + ` FROM (SELECT *, ROW_NUMBER() OVER (
				PARTITION BY CASE WHEN from_me = 1 THEN '' ELSE sender_jid END
				ORDER BY updated_at DESC) AS rn
			FROM locations WHERE ` + strings.Join(where, " AND ") + `) WHERE rn = 1`
	}
	query += ` ORDER BY updated_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Location
	for rows.Next() {
		var l Location
		var sent, updated int64
		if err := rows.Scan(&l.ChatJID, &l.MessageID, &l.SenderJID, &l.SenderName, &l.FromMe, &l.Live,
			&l.Latitude, &l.Longitude, &l.Name, &l.Address, &l.Caption, &l.AccuracyM, &l.SpeedMps, &l.Heading,
			&l.Sequence, &sent, &updated, &l.Updates); err != nil {
			return nil, err
		}
		l.SentAt, l.UpdatedAt = time.UnixMilli(sent), time.UnixMilli(updated)
		out = append(out, l)
	}
	return out, rows.Err()
}

// coordsSuffix matches the "lat,lon" that describe() puts at the end of the
// text of location messages.
var coordsSuffix = regexp.MustCompile(`(?:^| — )(-?\d+(?:\.\d+)?),(-?\d+(?:\.\d+)?)$`)

// BackfillLocations creates the location rows of location messages stored
// before locations had their own table, reading the coordinates back from the
// message text. It returns how many it added; running it again adds none.
func (s *Store) BackfillLocations() (int, error) {
	rows, err := s.db.Query(`SELECT m.account, m.chat_jid, m.message_id, m.sender_jid, m.sender_name, m.from_me,
			m.type, m.text, m.timestamp
		FROM messages m
		WHERE m.type IN ('location', 'live_location') AND m.deleted = 0 AND NOT EXISTS (
			SELECT 1 FROM locations l
			WHERE l.account = m.account AND l.chat_jid = m.chat_jid AND l.message_id = m.message_id)`)
	if err != nil {
		return 0, err
	}

	type pending struct {
		account string
		loc     Location
	}
	var found []pending
	for rows.Next() {
		var account, msgType, text string
		var ts int64
		var l Location
		if err := rows.Scan(&account, &l.ChatJID, &l.MessageID, &l.SenderJID, &l.SenderName, &l.FromMe, &msgType, &text, &ts); err != nil {
			rows.Close()
			return 0, err
		}
		if !parseLocationText(msgType, text, &l) {
			continue
		}
		l.SentAt = time.Unix(ts, 0) // messages keep seconds
		l.UpdatedAt = l.SentAt
		found = append(found, pending{account, l})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	for _, p := range found {
		if err := s.SetLocation(p.account, p.loc); err != nil {
			return 0, err
		}
	}
	return len(found), nil
}

// parseLocationText reads back what describe() wrote: "name — address — lat,lon"
// for pins and "caption — lat,lon" for live locations, every part optional but
// the coordinates.
func parseLocationText(msgType, text string, l *Location) bool {
	m := coordsSuffix.FindStringSubmatchIndex(text)
	if m == nil {
		return false
	}
	lat, err1 := strconv.ParseFloat(text[m[2]:m[3]], 64)
	lon, err2 := strconv.ParseFloat(text[m[4]:m[5]], 64)
	if err1 != nil || err2 != nil {
		return false
	}
	l.Latitude, l.Longitude = lat, lon

	var parts []string
	if rest := text[:m[0]]; rest != "" {
		parts = strings.Split(rest, " — ")
	}
	if msgType == "live_location" {
		l.Live = true
		l.Caption = strings.Join(parts, " — ")
		return true
	}
	switch len(parts) {
	case 0:
	case 1:
		l.Name = parts[0]
	default:
		l.Name = parts[0]
		l.Address = strings.Join(parts[1:], " — ")
	}
	return true
}
