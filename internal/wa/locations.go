package wa

import (
	"go.mau.fi/whatsmeow/proto/waE2E"

	"github.com/gerswin/whatsapp-mcp/internal/store"
)

// locationOf returns the location carried by a stored message, if any. For a
// live location the position is the one in this event: the first when it is
// shared, a newer one for each update WhatsApp delivers.
func locationOf(msg store.Message, wm *waE2E.Message) (store.Location, bool) {
	l := store.Location{
		ChatJID:    msg.ChatJID,
		MessageID:  msg.ID,
		SenderJID:  msg.SenderJID,
		SenderName: msg.SenderName,
		FromMe:     msg.FromMe,
		SentAt:     msg.Timestamp,
		UpdatedAt:  msg.Timestamp,
	}
	switch {
	case wm.GetLocationMessage() != nil:
		p := wm.GetLocationMessage()
		l.Latitude, l.Longitude = p.GetDegreesLatitude(), p.GetDegreesLongitude()
		l.Name, l.Address = p.GetName(), p.GetAddress()
		l.AccuracyM, l.SpeedMps, l.Heading = p.GetAccuracyInMeters(), p.GetSpeedInMps(), p.GetDegreesClockwiseFromMagneticNorth()
		l.Live = p.GetIsLive()
	case wm.GetLiveLocationMessage() != nil:
		p := wm.GetLiveLocationMessage()
		l.Live = true
		l.Latitude, l.Longitude = p.GetDegreesLatitude(), p.GetDegreesLongitude()
		l.Caption = p.GetCaption()
		l.AccuracyM, l.SpeedMps, l.Heading = p.GetAccuracyInMeters(), p.GetSpeedInMps(), p.GetDegreesClockwiseFromMagneticNorth()
		l.Sequence = p.GetSequenceNumber()
	default:
		return store.Location{}, false
	}
	return l, true
}

// captureLocation indexes the location of a message that was just stored.
// Live updates are logged (without coordinates) so it can be seen whether
// WhatsApp delivers them to this linked device at all.
func (m *Manager) captureLocation(account string, msg store.Message, wm *waE2E.Message, live bool) {
	l, ok := locationOf(msg, wm)
	if !ok {
		return
	}
	if err := m.store.SetLocation(account, l); err != nil {
		m.log.Error("failed to save location", "account", account, "id", msg.ID, "err", err)
		return
	}
	if l.Live && live {
		m.log.Info("live location received", "account", account, "chat", msg.ChatJID, "id", msg.ID, "sequence", l.Sequence)
	}
}
