package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gerswin/whatsapp-mcp/internal/store"
	"github.com/gerswin/whatsapp-mcp/internal/uploads"
	"github.com/gerswin/whatsapp-mcp/internal/wa"
)

const (
	tokenA = "token-a"
	tokenB = "token-b"
	alice  = "5511911112222@s.whatsapp.net"
)

// fakeBackend stands in for WhatsApp. Embedding the interface means only the
// methods under test need bodies; anything else panics loudly if reached.
type fakeBackend struct {
	Backend
	texts []sentText
	voice []sentText
	media []wa.MediaRequest
}

type sentText struct{ account, to, text, replyTo string }

func (*fakeBackend) AccountByToken(token string) (string, bool) {
	switch token {
	case tokenA:
		return "inst-a", true
	case tokenB:
		return "inst-b", true
	}
	return "", false
}

func (*fakeBackend) AccountExists(name string) bool { return name == "inst-a" || name == "inst-b" }

func (*fakeBackend) Status(account string) wa.AccountStatus {
	return wa.AccountStatus{Account: account, Connected: true, Name: "Ventas WA"}
}

func (*fakeBackend) ContactName(context.Context, string, string) string { return "" }

func (f *fakeBackend) SendText(_ context.Context, account, to, text, replyTo string) (wa.Sent, error) {
	f.texts = append(f.texts, sentText{account, to, text, replyTo})
	return wa.Sent{MessageID: "SENT1", Chat: alice, Timestamp: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}, nil
}

func (f *fakeBackend) SendVoiceNote(_ context.Context, account, to, text, replyTo string) (wa.Sent, error) {
	f.voice = append(f.voice, sentText{account, to, text, replyTo})
	return wa.Sent{MessageID: "VOICE1", Chat: alice, Timestamp: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}, nil
}

func (f *fakeBackend) SendMedia(_ context.Context, _ string, req wa.MediaRequest) (wa.Sent, error) {
	f.media = append(f.media, req)
	return wa.Sent{MessageID: "MEDIA1", Chat: alice, Timestamp: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}, nil
}

func (*fakeBackend) Media(_ context.Context, account, chat, id string) (*wa.Media, error) {
	switch id {
	case "img":
		return &wa.Media{Kind: "image", Image: []byte{0xFF, 0xD8, 0xFF}}, nil
	case "voice":
		return &wa.Media{Kind: "voice_note", Text: "llego en diez minutos"}, nil
	case "silent":
		return &wa.Media{Kind: "voice_note"}, nil
	}
	return nil, errors.New("that message is not in the stored history of this chat")
}

const channel = "120363000000000009@newsletter"

func (*fakeBackend) Channels(context.Context, string) ([]wa.Channel, error) {
	return []wa.Channel{{JID: channel, Name: "Noticias", Subscribers: 1200, Role: "subscriber", Verified: true}}, nil
}

func (*fakeBackend) ChannelMessages(_ context.Context, _, jid string, limit, before int) ([]wa.ChannelMessage, error) {
	if jid != channel {
		return nil, errors.New("channel must be a channel JID ending in @newsletter (see list_channels)")
	}
	return []wa.ChannelMessage{
		{ID: 41, Type: "text", Text: "Abrimos el lunes", Views: 300, Reactions: map[string]int{"👍": 12}, Timestamp: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)},
		{ID: 42, Type: "image", Text: "Nuevo local", HasMedia: true, Timestamp: time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)},
	}, nil
}

type headerTransport struct {
	header, value string
}

func (h headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set(h.header, h.value)
	return http.DefaultTransport.RoundTrip(req)
}

// lastUploads is the upload store of the last startServer call.
var lastUploads *uploads.Store

// revokeAccount is the function returned by the last Register call.
var revokeAccount func(string) error

func startServer(t *testing.T, st *store.Store) (*httptest.Server, *fakeBackend) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	if st == nil {
		var err error
		if st, err = store.Open(filepath.Join(t.TempDir(), "empty.db")); err != nil {
			t.Fatalf("open store: %v", err)
		}
		t.Cleanup(func() { st.Close() })
	}

	pending, err := uploads.Open(filepath.Join(t.TempDir(), "uploads"), time.Minute)
	if err != nil {
		t.Fatalf("open uploads: %v", err)
	}
	lastUploads = pending

	backend := &fakeBackend{}
	r := gin.New()
	if revokeAccount, err = Register(r, Config{
		Backend:       backend,
		Accounts:      backend,
		Store:         st,
		OAuthDBPath:   filepath.Join(t.TempDir(), "oauth.db"),
		Version:       "test",
		Transcription: true,
		VoiceNotes:    true,
		Uploads:       pending,
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv, backend
}

func connect(t *testing.T, srv *httptest.Server, header, value string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:             srv.URL + Path,
		HTTPClient:           &http.Client{Transport: headerTransport{header, value}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// call invokes a tool and decodes its structured result into out.
func call(t *testing.T, session *mcp.ClientSession, name string, args any, out any) *mcp.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error: %v", name, err)
	}
	if out != nil {
		if res.IsError {
			t.Fatalf("%s: tool error: %+v", name, res.Content)
		}
		raw, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s: decode %s: %v", name, raw, err)
		}
	}
	return res
}

func seededStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "messages.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := st.Save("inst-a",
		store.Message{ID: "m1", ChatJID: alice, SenderJID: alice, SenderName: "Alice", Type: "text", Text: "¿Tienen stock del modelo X?", Timestamp: base},
		store.Message{ID: "m2", ChatJID: alice, FromMe: true, Type: "text", Text: "Sí, quedan 3", Timestamp: base.Add(time.Minute)},
		store.Message{ID: "img", ChatJID: alice, SenderJID: alice, Type: "image", Timestamp: base.Add(-time.Minute), Media: []byte{1}},
	); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := st.Save("inst-b", store.Message{ID: "s1", ChatJID: alice, SenderJID: alice, Type: "text", Text: "stock privado de otra cuenta", Timestamp: base}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := st.SetChatName("inst-a", alice, "Alice"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return st
}

func TestRejectsMissingOrInvalidToken(t *testing.T) {
	srv, _ := startServer(t, nil)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

	for name, header := range map[string][2]string{
		"no token":      {"X-Nothing", "x"},
		"unknown token": {"apikey", "nope"},
		"basic scheme":  {"Authorization", "Basic " + tokenA},
		"fake oauth":    {"Authorization", "Bearer " + accessTokenPrefix + "made-up"},
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+Path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set(header[0], header[1])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, resp.StatusCode)
		}
		if resp.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("%s: missing WWW-Authenticate header", name)
		}
	}
}

func TestHistoryToolsAreScopedToTheAccount(t *testing.T) {
	srv, _ := startServer(t, seededStore(t))
	session := connect(t, srv, "apikey", tokenA)

	var status statusOutput
	call(t, session, "get_status", map[string]any{}, &status)
	if status.Account != "inst-a" || !status.Connected || status.LoggedIn || status.Name != "Ventas WA" {
		t.Fatalf("unexpected status: %+v", status)
	}

	var chats listChatsOutput
	call(t, session, "list_chats", map[string]any{}, &chats)
	if len(chats.Chats) != 1 {
		t.Fatalf("want 1 chat, got %+v", chats.Chats)
	}
	if c := chats.Chats[0]; c.JID != alice || c.Name != "Alice" || c.IsGroup || c.MessageCount != 3 || c.LastMessage != "You: Sí, quedan 3" {
		t.Fatalf("unexpected chat: %+v", c)
	}

	// A bare phone number must resolve to the same chat as its JID.
	var msgs getMessagesOutput
	call(t, session, "get_messages", map[string]any{"chat": "+55 11 91111-2222"}, &msgs)
	if len(msgs.Messages) != 3 || msgs.Messages[0].ID != "img" || msgs.Messages[1].ID != "m1" || msgs.Messages[2].ID != "m2" {
		t.Fatalf("unexpected messages: %+v", msgs.Messages)
	}
	if m := msgs.Messages[0]; !m.HasMedia || m.Type != "image" {
		t.Fatalf("image should be flagged as openable: %+v", m)
	}
	if m := msgs.Messages[1]; m.Sender != alice || m.SenderName != "Alice" || m.FromMe || m.HasMedia {
		t.Fatalf("unexpected incoming message: %+v", m)
	}
	if m := msgs.Messages[2]; !m.FromMe || m.Sender != "" {
		t.Fatalf("unexpected outgoing message: %+v", m)
	}

	var found searchMessagesOutput
	call(t, session, "search_messages", map[string]any{"query": "STOCK"}, &found)
	if len(found.Messages) != 1 || found.Messages[0].ID != "m1" || found.Messages[0].Chat != alice || found.Messages[0].ChatName != "Alice" {
		t.Fatalf("search leaked or missed messages: %+v", found.Messages)
	}

	// The other token sees only its own account's data.
	other := connect(t, srv, "Authorization", "Bearer "+tokenB)
	call(t, other, "search_messages", map[string]any{"query": "stock"}, &found)
	if len(found.Messages) != 1 || found.Messages[0].ID != "s1" {
		t.Fatalf("account B got: %+v", found.Messages)
	}
}

func TestSendTextAndInputValidation(t *testing.T) {
	srv, backend := startServer(t, seededStore(t))
	session := connect(t, srv, "apikey", tokenA)

	var out sentOutput
	call(t, session, "send_text", map[string]any{"to": "5511911112222", "text": "Hola", "reply_to": "m1"}, &out)
	if out.MessageID != "SENT1" || out.Chat != alice || out.Timestamp != "2026-01-01T12:00:00Z" {
		t.Fatalf("unexpected send result: %+v", out)
	}
	if len(backend.texts) != 1 {
		t.Fatalf("SendText called %d times", len(backend.texts))
	}
	if got := backend.texts[0]; got != (sentText{"inst-a", "5511911112222", "Hola", "m1"}) {
		t.Fatalf("unexpected SendText call: %+v", got)
	}

	// Handler-level validation surfaces as a tool error, and nothing is sent.
	res := call(t, session, "send_text", map[string]any{"to": "5511911112222", "text": "   "}, nil)
	if !res.IsError {
		t.Fatalf("blank text should be a tool error")
	}
	// Schema-level validation: missing required argument.
	if res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "send_text", Arguments: map[string]any{"text": "x"}}); err == nil && !res.IsError {
		t.Fatalf("missing 'to' should be rejected")
	}
	if len(backend.texts) != 1 {
		t.Fatalf("invalid calls reached SendText (%d calls)", len(backend.texts))
	}
}

// postFile uploads content to url as multipart form field "file".
func postFile(t *testing.T, url, field, name string, content []byte) (int, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile(field, name)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(content)
	form.Close()

	resp, err := http.Post(url, form.FormDataContentType(), &body)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestSendLocalFile(t *testing.T) {
	srv, backend := startServer(t, nil)
	session := connect(t, srv, "apikey", tokenA)

	var slot prepareUploadOutput
	call(t, session, "prepare_upload", map[string]any{}, &slot)
	if !strings.HasPrefix(slot.UploadURL, srv.URL+UploadPath+"/") || !strings.HasSuffix(slot.UploadURL, slot.UploadID) {
		t.Fatalf("unexpected upload address: %+v", slot)
	}

	// The upload itself carries no token: the address is the credential.
	if status, out := postFile(t, slot.UploadURL, "attachment", "a.pdf", []byte("x")); status != http.StatusBadRequest {
		t.Fatalf("a wrong field name = %d %v", status, out)
	}
	status, out := postFile(t, slot.UploadURL, "file", "../informe final.pdf", []byte("%PDF-1.4 contenido"))
	if status != http.StatusOK || out["upload_id"] != slot.UploadID || out["filename"] != "informe final.pdf" {
		t.Fatalf("upload = %d %v", status, out)
	}
	if status, _ := postFile(t, slot.UploadURL, "file", "otro.pdf", []byte("x")); status != http.StatusConflict {
		t.Fatalf("a second file to the same address = %d, want 409", status)
	}
	if status, _ := postFile(t, srv.URL+UploadPath+"/up_00000000000000000000000000000000", "file", "a.pdf", []byte("x")); status != http.StatusNotFound {
		t.Fatalf("an unknown address = %d, want 404", status)
	}

	var sent sentOutput
	call(t, session, "send_media", map[string]any{"to": "5511911112222", "upload_id": slot.UploadID, "type": "document"}, &sent)
	if sent.MessageID != "MEDIA1" || len(backend.media) != 1 || backend.media[0].UploadID != slot.UploadID || backend.media[0].URL != "" {
		t.Fatalf("unexpected send: %+v %+v", sent, backend.media)
	}

	// The file belongs to the account that reserved the address.
	if _, _, err := lastUploads.Read("inst-b", slot.UploadID); err == nil {
		t.Fatal("another account could read the upload")
	}
	if data, info, err := lastUploads.Read("inst-a", slot.UploadID); err != nil || string(data) != "%PDF-1.4 contenido" || info.Filename != "informe final.pdf" {
		t.Fatalf("Read = %q %+v %v", data, info, err)
	}

	for _, args := range []map[string]any{
		{"to": "5511911112222", "type": "document"},
		{"to": "5511911112222", "type": "document", "url": "https://example.com/a.pdf", "upload_id": slot.UploadID},
	} {
		if res := call(t, session, "send_media", args, nil); !res.IsError {
			t.Fatalf("send_media %v should be a tool error", args)
		}
	}
	if len(backend.media) != 1 {
		t.Fatalf("invalid calls reached SendMedia (%d calls)", len(backend.media))
	}
}

func TestSendVoiceNote(t *testing.T) {
	srv, backend := startServer(t, nil)
	session := connect(t, srv, "apikey", tokenA)

	var out sentOutput
	call(t, session, "send_voice_note", map[string]any{"to": "5511911112222", "text": "  Llego en diez minutos  "}, &out)
	if out.MessageID != "VOICE1" {
		t.Fatalf("unexpected result: %+v", out)
	}
	if len(backend.voice) != 1 || backend.voice[0] != (sentText{"inst-a", "5511911112222", "Llego en diez minutos", ""}) {
		t.Fatalf("unexpected SendVoiceNote calls: %+v", backend.voice)
	}

	// Blank or oversized text never reaches the paid text-to-speech call.
	for _, text := range []string{"   ", strings.Repeat("a", 5001)} {
		if res := call(t, session, "send_voice_note", map[string]any{"to": "5511911112222", "text": text}, nil); !res.IsError {
			t.Fatalf("text of %d characters should be a tool error", len(text))
		}
	}
	if len(backend.voice) != 1 {
		t.Fatalf("invalid calls reached SendVoiceNote (%d calls)", len(backend.voice))
	}
}

// Without text-to-speech configured the tool is not offered at all.
func TestVoiceNotesAreOptIn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st, err := store.Open(filepath.Join(t.TempDir(), "empty.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	backend := &fakeBackend{}
	r := gin.New()
	if _, err := Register(r, Config{Backend: backend, Accounts: backend, Store: st, OAuthDBPath: filepath.Join(t.TempDir(), "oauth.db"), Version: "test"}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	res, err := connect(t, srv, "apikey", tokenA).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range res.Tools {
		if tool.Name == "send_voice_note" {
			t.Fatal("send_voice_note is offered without text-to-speech configured")
		}
	}
}

func TestGetMedia(t *testing.T) {
	srv, _ := startServer(t, seededStore(t))
	session := connect(t, srv, "apikey", tokenA)

	// Images come back as an image block the assistant can look at.
	res := call(t, session, "get_media", map[string]any{"chat": alice, "message_id": "img"}, nil)
	if res.IsError || len(res.Content) != 2 {
		t.Fatalf("unexpected image result: %+v", res)
	}
	img, ok := res.Content[0].(*mcp.ImageContent)
	if !ok || img.MIMEType != "image/jpeg" || string(img.Data) != "\xFF\xD8\xFF" {
		t.Fatalf("first block should be the JPEG: %+v", res.Content[0])
	}

	// Audio comes back as its transcript.
	res = call(t, session, "get_media", map[string]any{"chat": alice, "message_id": "voice"}, nil)
	text, ok := res.Content[0].(*mcp.TextContent)
	if res.IsError || !ok || !strings.Contains(text.Text, "llego en diez minutos") || !strings.Contains(text.Text, "voice_note") {
		t.Fatalf("unexpected transcript result: %+v", res.Content)
	}

	res = call(t, session, "get_media", map[string]any{"chat": alice, "message_id": "silent"}, nil)
	if text, ok := res.Content[0].(*mcp.TextContent); res.IsError || !ok || !strings.Contains(text.Text, "No speech") {
		t.Fatalf("empty transcript should be explained: %+v", res.Content)
	}

	// Backend failures are tool errors the assistant can read, not protocol errors.
	res = call(t, session, "get_media", map[string]any{"chat": alice, "message_id": "missing"}, nil)
	if !res.IsError {
		t.Fatalf("unknown message should be a tool error")
	}
}

func TestToolList(t *testing.T) {
	srv, _ := startServer(t, nil)
	session := connect(t, srv, "apikey", tokenA)
	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		tools[tool.Name] = tool
	}

	want := []string{
		"get_status", "list_chats", "get_messages", "search_messages", "get_media", "get_locations",
		"list_contacts", "check_numbers", "list_groups", "get_group_info",
		"list_channels", "get_channel_messages",
		"send_text", "send_media", "prepare_upload", "send_voice_note", "send_location", "send_poll", "react_to_message", "mark_read",
	}
	for _, name := range want {
		if _, ok := tools[name]; !ok {
			t.Errorf("tool %s is missing", name)
		}
	}
	if len(tools) != len(want) {
		t.Errorf("expected %d tools, got %d", len(want), len(tools))
	}

	for _, name := range []string{"get_messages", "get_media", "get_locations"} {
		if a := tools[name].Annotations; a == nil || !a.ReadOnlyHint {
			t.Errorf("%s should be annotated read-only: %+v", name, a)
		}
	}
	if a := tools["send_text"].Annotations; a == nil || a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint {
		t.Errorf("send_text should be a non-destructive write: %+v", a)
	}
}

func TestReactionsAndPollResults(t *testing.T) {
	st := seededStore(t)
	const group, bob = "120363000000000001@g.us", "5511977776666@s.whatsapp.net"
	when := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

	if err := st.Save("inst-a", store.Message{
		ID: "poll", ChatJID: group, SenderJID: alice, Type: "poll", Text: "¿Día? — Lunes | Martes",
		Timestamp: when, PollOptions: []string{"Lunes", "Martes"},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	_ = st.SetReaction("inst-a", alice, "m1", "me", true, "👍", when)
	_ = st.SetPollVote("inst-a", group, "poll", bob, false, []string{"Martes"}, when)
	_ = st.SetPollVote("inst-a", group, "poll", "me", true, []string{"Martes"}, when.Add(time.Second))
	// Another account's reaction on the same ids must never leak.
	_ = st.SetReaction("inst-b", alice, "m1", bob, false, "💩", when)

	srv, _ := startServer(t, st)
	session := connect(t, srv, "apikey", tokenA)

	var chat getMessagesOutput
	call(t, session, "get_messages", map[string]any{"chat": alice}, &chat)
	var m1 *messageOutput
	for i := range chat.Messages {
		if chat.Messages[i].ID == "m1" {
			m1 = &chat.Messages[i]
		}
	}
	if m1 == nil || len(m1.Reactions) != 1 || m1.Reactions[0].Emoji != "👍" || !m1.Reactions[0].FromMe {
		t.Fatalf("unexpected reactions on m1: %+v", m1)
	}

	var polls getMessagesOutput
	call(t, session, "get_messages", map[string]any{"chat": group}, &polls)
	if len(polls.Messages) != 1 {
		t.Fatalf("expected the poll, got %+v", polls.Messages)
	}
	results := polls.Messages[0].PollResults
	if len(results) != 2 || results[0].Option != "Lunes" || results[0].Votes != 0 ||
		results[1].Option != "Martes" || results[1].Votes != 2 || len(results[1].Voters) != 2 ||
		results[1].Voters[0].JID != bob || !results[1].Voters[1].FromMe {
		t.Fatalf("unexpected poll results: %+v", results)
	}
}

func TestChannels(t *testing.T) {
	srv, _ := startServer(t, nil)
	session := connect(t, srv, "apikey", tokenA)

	var list listChannelsOutput
	call(t, session, "list_channels", map[string]any{}, &list)
	if len(list.Channels) != 1 || list.Channels[0].JID != channel || list.Channels[0].Name != "Noticias" || !list.Channels[0].Verified {
		t.Fatalf("unexpected channels: %+v", list.Channels)
	}

	var posts getChannelMessagesOutput
	call(t, session, "get_channel_messages", map[string]any{"channel": channel}, &posts)
	if len(posts.Messages) != 2 || posts.Messages[0].ID != "41" || posts.Messages[0].Reactions["👍"] != 12 ||
		posts.Messages[1].ID != "42" || !posts.Messages[1].HasMedia {
		t.Fatalf("unexpected posts: %+v", posts.Messages)
	}

	if res := call(t, session, "get_channel_messages", map[string]any{"channel": alice}, nil); !res.IsError {
		t.Fatalf("a chat JID must not be accepted as a channel")
	}
}

func TestGetLocations(t *testing.T) {
	st := seededStore(t)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, l := range []store.Location{
		{ChatJID: alice, MessageID: "pin", SenderJID: alice, SenderName: "Alice", Latitude: 10.491016, Longitude: -66.902061,
			Name: "Café", Address: "Av. Principal 12", SentAt: base, UpdatedAt: base},
		{ChatJID: alice, MessageID: "live", SenderJID: alice, SenderName: "Alice", Live: true, Latitude: 10.5, Longitude: -66.8,
			Caption: "voy", Sequence: 3, SentAt: base.Add(time.Minute), UpdatedAt: base.Add(5 * time.Minute)},
	} {
		if err := st.SetLocation("inst-a", l); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetLocation("inst-b", store.Location{ChatJID: alice, MessageID: "other", SenderJID: alice, SentAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}

	srv, _ := startServer(t, st)
	session := connect(t, srv, "apikey", tokenA)

	var out getLocationsOutput
	call(t, session, "get_locations", map[string]any{}, &out)
	if len(out.Locations) != 2 {
		t.Fatalf("want 2 locations of this account, got %+v", out.Locations)
	}
	live, pin := out.Locations[0], out.Locations[1]
	if !live.Live || live.ID != "live" || live.Latitude != 10.5 || live.Caption != "voy" || live.Sequence != 3 ||
		live.UpdatedAt != "2026-01-01T12:05:00Z" || live.SentAt != "2026-01-01T12:01:00Z" || live.ChatName != "Alice" {
		t.Fatalf("live = %+v", live)
	}
	if pin.Live || pin.Name != "Café" || pin.Address != "Av. Principal 12" || pin.SenderName != "Alice" ||
		pin.MapsURL != "https://www.google.com/maps?q=10.491016,-66.902061" {
		t.Fatalf("pin = %+v", pin)
	}

	call(t, session, "get_locations", map[string]any{"live_only": true}, &out)
	if len(out.Locations) != 1 || out.Locations[0].ID != "live" {
		t.Fatalf("live_only: %+v", out.Locations)
	}
	call(t, session, "get_locations", map[string]any{"latest_per_person": true}, &out)
	if len(out.Locations) != 1 || out.Locations[0].ID != "live" {
		t.Fatalf("latest_per_person: %+v", out.Locations)
	}
	call(t, session, "get_locations", map[string]any{"since": "2026-01-01T12:03:00Z"}, &out)
	if len(out.Locations) != 1 || out.Locations[0].ID != "live" {
		t.Fatalf("since: %+v", out.Locations)
	}
	if res := call(t, session, "get_locations", map[string]any{"since": "ayer"}, nil); !res.IsError {
		t.Fatal("an invalid 'since' should be a tool error")
	}
}
