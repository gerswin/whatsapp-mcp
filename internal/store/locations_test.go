package store

import (
	"math"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestSetLocationKeepsLatestLivePosition(t *testing.T) {
	s := newStore(t)
	const chat, ana = "111@s.whatsapp.net", "111@s.whatsapp.net"

	start := Location{ChatJID: chat, MessageID: "live1", SenderJID: ana, SenderName: "Ana", Live: true,
		Latitude: 10.5, Longitude: -66.9, Caption: "voy en camino", Sequence: 1, SentAt: at(1), UpdatedAt: at(1)}
	if err := s.SetLocation("inst", start); err != nil {
		t.Fatalf("SetLocation: %v", err)
	}

	moved := start
	moved.Latitude, moved.Longitude, moved.Sequence, moved.UpdatedAt = 10.6, -66.8, 2, at(3)
	if err := s.SetLocation("inst", moved); err != nil {
		t.Fatalf("SetLocation update: %v", err)
	}
	// An older update arriving late must not move the pin back.
	stale := start
	stale.Latitude, stale.Sequence, stale.UpdatedAt = 9.0, 1, at(2)
	if err := s.SetLocation("inst", stale); err != nil {
		t.Fatalf("SetLocation stale: %v", err)
	}

	got, err := s.Locations("inst", LocationQuery{})
	if err != nil {
		t.Fatalf("Locations: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d locations, want 1: %+v", len(got), got)
	}
	l := got[0]
	if !near(l.Latitude, 10.6) || !near(l.Longitude, -66.8) || l.Sequence != 2 || !l.UpdatedAt.Equal(at(3)) {
		t.Fatalf("live location not at latest position: %+v", l)
	}
	if !l.SentAt.Equal(at(1)) || l.Caption != "voy en camino" || l.SenderName != "Ana" || !l.Live {
		t.Fatalf("live location lost its original data: %+v", l)
	}
	if l.Updates != 2 {
		t.Fatalf("updates = %d, want 2 (start + one newer position)", l.Updates)
	}
}

func TestLocationsFilters(t *testing.T) {
	s := newStore(t)
	const alice, bob, group = "111@s.whatsapp.net", "222@s.whatsapp.net", "123@g.us"

	for _, l := range []Location{
		{ChatJID: alice, MessageID: "a1", SenderJID: alice, Latitude: 1, Longitude: 1, Name: "Casa", SentAt: at(1), UpdatedAt: at(1)},
		{ChatJID: alice, MessageID: "a2", SenderJID: alice, Latitude: 2, Longitude: 2, Name: "Oficina", SentAt: at(5), UpdatedAt: at(5)},
		{ChatJID: group, MessageID: "g1", SenderJID: bob, Live: true, Latitude: 3, Longitude: 3, SentAt: at(2), UpdatedAt: at(9)},
		{ChatJID: group, MessageID: "g2", SenderJID: alice, Latitude: 4, Longitude: 4, SentAt: at(3), UpdatedAt: at(3)},
	} {
		if err := s.SetLocation("inst", l); err != nil {
			t.Fatalf("SetLocation %s: %v", l.MessageID, err)
		}
	}
	if err := s.SetLocation("other", Location{ChatJID: alice, MessageID: "x", SenderJID: alice, SentAt: at(7), UpdatedAt: at(7)}); err != nil {
		t.Fatal(err)
	}

	ids := func(q LocationQuery) []string {
		t.Helper()
		got, err := s.Locations("inst", q)
		if err != nil {
			t.Fatalf("Locations(%+v): %v", q, err)
		}
		var out []string
		for _, l := range got {
			out = append(out, l.MessageID)
		}
		return out
	}
	check := func(name string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: got %v, want %v", name, got, want)
			}
		}
	}

	check("all, latest position first", ids(LocationQuery{}), "g1", "a2", "g2", "a1")
	check("one chat", ids(LocationQuery{ChatJID: alice}), "a2", "a1")
	check("since", ids(LocationQuery{Since: at(4)}), "g1", "a2")
	check("live only", ids(LocationQuery{LiveOnly: true}), "g1")
	check("limit", ids(LocationQuery{Limit: 2}), "g1", "a2")
	check("latest per sender", ids(LocationQuery{LatestPerSender: true}), "g1", "a2")
}

func TestLocationsFollowMessageDeletion(t *testing.T) {
	s := newStore(t)
	const alice = "111@s.whatsapp.net"
	if err := s.Save("inst", Message{ID: "a1", ChatJID: alice, SenderJID: alice, Type: "location", Text: "Casa — 1.000000,1.000000", Timestamp: at(1)}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLocation("inst", Location{ChatJID: alice, MessageID: "a1", SenderJID: alice, Latitude: 1, Longitude: 1, SentAt: at(1), UpdatedAt: at(1)}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeleted("inst", alice, "a1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Locations("inst", LocationQuery{}); len(got) != 0 {
		t.Fatalf("location of a deleted message is still listed: %+v", got)
	}
}

func TestBackfillLocationsFromStoredMessages(t *testing.T) {
	s := newStore(t)
	const alice, bob = "111@s.whatsapp.net", "222@s.whatsapp.net"
	err := s.Save("inst",
		Message{ID: "p1", ChatJID: alice, SenderJID: alice, SenderName: "Alice", Type: "location", Text: "Café Arábica — Av. Principal 12 — 10.491016,-66.902061", Timestamp: at(1)},
		Message{ID: "p2", ChatJID: alice, FromMe: true, Type: "location", Text: "4.711000,-74.072100", Timestamp: at(2)},
		Message{ID: "l1", ChatJID: bob, SenderJID: bob, Type: "live_location", Text: "llegando — 6.250000,-75.560000", Timestamp: at(3)},
		Message{ID: "t1", ChatJID: bob, SenderJID: bob, Type: "text", Text: "1.0,2.0", Timestamp: at(4)},
	)
	if err != nil {
		t.Fatal(err)
	}

	n, err := s.BackfillLocations()
	if err != nil {
		t.Fatalf("BackfillLocations: %v", err)
	}
	if n != 3 {
		t.Fatalf("backfilled %d, want 3", n)
	}
	// Running it again finds nothing new.
	if n, _ := s.BackfillLocations(); n != 0 {
		t.Fatalf("second backfill added %d, want 0", n)
	}

	got, err := s.Locations("inst", LocationQuery{})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Location{}
	for _, l := range got {
		byID[l.MessageID] = l
	}

	p1 := byID["p1"]
	if p1.Name != "Café Arábica" || p1.Address != "Av. Principal 12" || !near(p1.Latitude, 10.491016) || !near(p1.Longitude, -66.902061) || p1.SenderName != "Alice" {
		t.Fatalf("p1 = %+v", p1)
	}
	if p2 := byID["p2"]; !p2.FromMe || p2.Name != "" || !near(p2.Latitude, 4.7110) {
		t.Fatalf("p2 = %+v", p2)
	}
	if l1 := byID["l1"]; !l1.Live || l1.Caption != "llegando" || !near(l1.Longitude, -75.56) || !l1.UpdatedAt.Equal(at(3)) {
		t.Fatalf("l1 = %+v", l1)
	}
	if _, ok := byID["t1"]; ok {
		t.Fatal("a text message was taken for a location")
	}
}
