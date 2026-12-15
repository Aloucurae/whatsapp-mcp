package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// WebhookPayload is the JSON body POSTed to WEBHOOK_URL for each stored message
type WebhookPayload struct {
	Event     string    `json:"event"`
	ID        string    `json:"id"`
	ChatJID   string    `json:"chat_jid"`
	ChatName  string    `json:"chat_name"`
	Sender    string    `json:"sender"`
	Content   string    `json:"content"`
	Timestamp time.Time `json:"timestamp"`
	IsFromMe  bool      `json:"is_from_me"`
	IsGroup   bool      `json:"is_group"`
	MediaType string    `json:"media_type,omitempty"`
	Filename  string    `json:"filename,omitempty"`

	// SenderPhone is the sender's phone number (digits only), resolved from the LID when needed
	SenderPhone string `json:"sender_phone"`
	// SavedName is the name this account saved the sender under (address book), not the push name
	SavedName string `json:"saved_name"`
	// HasHistory tells whether the chat had messages before this one
	HasHistory bool `json:"has_history"`
}

// WebhookSender delivers message events to an external HTTP endpoint
type WebhookSender struct {
	url           string
	secret        string
	includeFromMe bool
	maxAttempts   int
	client        *http.Client
	logger        waLog.Logger
}

// NewWebhookSender builds a sender from environment variables.
// Returns nil when WEBHOOK_URL is not set (webhooks disabled).
//
//	WEBHOOK_URL               destination URL (required to enable)
//	WEBHOOK_SECRET            if set, body is signed with HMAC-SHA256 in X-Webhook-Signature
//	WEBHOOK_INCLUDE_FROM_ME   "true" to also send messages sent by this account (default false)
func NewWebhookSender(logger waLog.Logger) *WebhookSender {
	url := strings.TrimSpace(os.Getenv("WEBHOOK_URL"))
	if url == "" {
		return nil
	}

	includeFromMe := strings.EqualFold(strings.TrimSpace(os.Getenv("WEBHOOK_INCLUDE_FROM_ME")), "true")

	logger.Infof("Webhook enabled: %s (include_from_me=%v)", url, includeFromMe)
	return &WebhookSender{
		url:           url,
		secret:        os.Getenv("WEBHOOK_SECRET"),
		includeFromMe: includeFromMe,
		maxAttempts:   3,
		client:        &http.Client{Timeout: 10 * time.Second},
		logger:        logger,
	}
}

// Send delivers the payload asynchronously so message handling is never blocked
func (w *WebhookSender) Send(payload WebhookPayload) {
	if w == nil {
		return
	}
	if payload.IsFromMe && !w.includeFromMe {
		return
	}

	go func() {
		body, err := json.Marshal(payload)
		if err != nil {
			w.logger.Warnf("Webhook: failed to marshal payload for %s: %v", payload.ID, err)
			return
		}

		for attempt := 1; attempt <= w.maxAttempts; attempt++ {
			err = w.post(body)
			if err == nil {
				return
			}
			if attempt < w.maxAttempts {
				time.Sleep(time.Duration(attempt*attempt) * time.Second)
			}
		}
		w.logger.Warnf("Webhook: giving up on message %s after %d attempts: %v", payload.ID, w.maxAttempts, err)
	}()
}

func (w *WebhookSender) post(body []byte) error {
	req, err := http.NewRequest(http.MethodPost, w.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if w.secret != "" {
		mac := hmac.New(sha256.New, []byte(w.secret))
		mac.Write(body)
		req.Header.Set("X-Webhook-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}

	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return nil
}

// senderDetails resolves the sender's phone number and the name saved in the address book.
// Contacts are keyed by phone number, so a LID sender is mapped to its phone first.
func senderDetails(client *whatsmeow.Client, info types.MessageInfo) (phone string, savedName string) {
	ctx := context.Background()
	pn := info.Sender.ToNonAD()
	if pn.Server == types.HiddenUserServer {
		if info.SenderAlt.Server == types.DefaultUserServer {
			pn = info.SenderAlt.ToNonAD()
		} else if alt, err := client.Store.LIDs.GetPNForLID(ctx, pn); err == nil && !alt.IsEmpty() {
			pn = alt
		}
	}
	if pn.Server != types.DefaultUserServer {
		return "", ""
	}
	contact, err := client.Store.Contacts.GetContact(ctx, pn)
	if err != nil || !contact.Found {
		return pn.User, ""
	}
	return pn.User, contact.FullName
}

// chatHasHistory tells whether the chat (under its LID or phone JID) already has other messages.
func chatHasHistory(client *whatsmeow.Client, messageStore *MessageStore, msg *events.Message) bool {
	jids := []string{msg.Info.Chat.String()}
	if !msg.Info.IsGroup {
		ctx := context.Background()
		if msg.Info.Chat.Server == types.HiddenUserServer {
			if pn, err := client.Store.LIDs.GetPNForLID(ctx, msg.Info.Chat); err == nil && !pn.IsEmpty() {
				jids = append(jids, pn.String())
			}
		} else if lid, err := client.Store.LIDs.GetLIDForPN(ctx, msg.Info.Chat); err == nil && !lid.IsEmpty() {
			jids = append(jids, lid.String())
		}
	}
	for _, jid := range jids {
		var exists bool
		err := messageStore.db.QueryRow(
			"SELECT EXISTS(SELECT 1 FROM messages WHERE chat_jid = ? AND id != ?)", jid, msg.Info.ID,
		).Scan(&exists)
		if err == nil && exists {
			return true
		}
	}
	return false
}
