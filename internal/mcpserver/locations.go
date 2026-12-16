package mcpserver

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gerswin/whatsapp-mcp/internal/store"
)

type locationOutput struct {
	ID         string  `json:"id" jsonschema:"id of the message that shared the location"`
	Chat       string  `json:"chat" jsonschema:"chat JID"`
	ChatName   string  `json:"chat_name,omitempty"`
	FromMe     bool    `json:"from_me" jsonschema:"true if this account shared it"`
	Sender     string  `json:"sender,omitempty" jsonschema:"JID of who shared it"`
	SenderName string  `json:"sender_name,omitempty"`
	Live       bool    `json:"live" jsonschema:"true for a live location; its position is the last update received"`
	Latitude   float64 `json:"latitude"`
	Longitude  float64 `json:"longitude"`
	Name       string  `json:"name,omitempty" jsonschema:"place name, for pins"`
	Address    string  `json:"address,omitempty" jsonschema:"place address, for pins"`
	Caption    string  `json:"caption,omitempty" jsonschema:"text written with a live location"`
	AccuracyM  uint32  `json:"accuracy_m,omitempty" jsonschema:"accuracy radius in meters, when reported"`
	SpeedMps   float32 `json:"speed_mps,omitempty" jsonschema:"speed in meters per second, when reported"`
	Sequence   int64   `json:"sequence,omitempty" jsonschema:"update number of a live location"`
	Updates    int     `json:"updates" jsonschema:"positions received: 1 for a pin, more when a live location kept reporting"`
	SentAt     string  `json:"sent_at" jsonschema:"RFC 3339 time it was shared"`
	UpdatedAt  string  `json:"updated_at" jsonschema:"RFC 3339 time of the position given"`
	MapsURL    string  `json:"maps_url" jsonschema:"Google Maps link to the position"`
}

type getLocationsInput struct {
	Chat            string `json:"chat,omitempty" jsonschema:"only locations of this chat JID or phone number"`
	Since           string `json:"since,omitempty" jsonschema:"only locations whose position is from this RFC 3339 time or later"`
	LiveOnly        bool   `json:"live_only,omitempty" jsonschema:"only live locations"`
	LatestPerPerson bool   `json:"latest_per_person,omitempty" jsonschema:"only the most recent location of each person (and of this account)"`
	Limit           int    `json:"limit,omitempty" jsonschema:"maximum locations to return (default 50, max 500)"`
}

type getLocationsOutput struct {
	Locations []locationOutput `json:"locations"`
}

func (t *tools) getLocations(ctx context.Context, in getLocationsInput) (getLocationsOutput, error) {
	q := store.LocationQuery{LiveOnly: in.LiveOnly, LatestPerSender: in.LatestPerPerson, Limit: limitOr(in.Limit, 50, 500)}
	if strings.TrimSpace(in.Chat) != "" {
		var err error
		if q.ChatJID, err = chatJID(in.Chat); err != nil {
			return getLocationsOutput{}, err
		}
	}
	if in.Since != "" {
		since, err := time.Parse(time.RFC3339, in.Since)
		if err != nil {
			return getLocationsOutput{}, errors.New("'since' must be an RFC 3339 timestamp, e.g. 2026-01-31T15:04:05Z")
		}
		q.Since = since
	}

	locs, err := t.store.Locations(t.account, q)
	if err != nil {
		return getLocationsOutput{}, err
	}
	people := t.people(ctx)
	chats := map[string]string{}

	out := getLocationsOutput{Locations: make([]locationOutput, 0, len(locs))}
	for _, l := range locs {
		chatName, ok := chats[l.ChatJID]
		if !ok {
			chatName = t.chatName(ctx, l.ChatJID, t.store.ChatName(t.account, l.ChatJID))
			chats[l.ChatJID] = chatName
		}
		senderName := l.SenderName
		if !l.FromMe {
			if name := people(l.SenderJID); name != "" {
				senderName = name
			}
		}
		out.Locations = append(out.Locations, locationOutput{
			ID:         l.MessageID,
			Chat:       l.ChatJID,
			ChatName:   chatName,
			FromMe:     l.FromMe,
			Sender:     l.SenderJID,
			SenderName: senderName,
			Live:       l.Live,
			Latitude:   l.Latitude,
			Longitude:  l.Longitude,
			Name:       l.Name,
			Address:    l.Address,
			Caption:    l.Caption,
			AccuracyM:  l.AccuracyM,
			SpeedMps:   l.SpeedMps,
			Sequence:   l.Sequence,
			Updates:    l.Updates,
			SentAt:     l.SentAt.UTC().Format(time.RFC3339),
			UpdatedAt:  l.UpdatedAt.UTC().Format(time.RFC3339),
			MapsURL:    mapsURL(l.Latitude, l.Longitude),
		})
	}
	return out, nil
}

func mapsURL(lat, lon float64) string {
	return "https://www.google.com/maps?q=" + strconv.FormatFloat(lat, 'f', 6, 64) + "," + strconv.FormatFloat(lon, 'f', 6, 64)
}
