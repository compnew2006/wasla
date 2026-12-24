package service

import (
	"context"
	"errors"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// chats:create (migration 030, owner order 2026-12-24): starting a
// conversation with a chat the tenant has never talked to is its own
// permission, separate from chats:write. chats:write alone replies
// in existing chats; the first outgoing message to a never-contacted
// chat additionally needs chats:create. The UI's new-chat dialog
// only opens the conversation — the send is the act that creates it,
// so the send paths enforce here, server-side, whatever the UI
// shows (the UI pin is a later step).
//
// Enforced user acts (interactive sends that can start a chat):
// text, media, link, poll, forward (target chat), and schedule
// creation (a future first message is still the user starting the
// conversation; it must not be a bypass around the send gate).
//
// Exempt paths, and why:
//   - Blast (SendBlastText): platform super-admin only, its own
//     gates (plan, opt-in, caps) already ran; allowNewChat is its
//     whole point. No tenant user is involved.
//   - Away reply (SendAwayReplyText) and system sends
//     (SendSystemText/SendSystemPoll: close-rating prompt): they
//     only ever answer/prompt inside a conversation that already
//     exists, and have no acting user whose permission could apply.
//   - Reaction / edit / revoke / poll-vote / history: they act on a
//     message or chat that must already exist; they cannot start a
//     conversation.
//   - Existing schedules firing, reschedule, pause/resume/cancel:
//     the creating act was checked at creation (or predates this
//     permission — migration 030 granted chats:create to every
//     chats:write role, and an already-armed schedule must not be
//     silently killed by a permission it was created under).
//   - Group creation/management: groups:* permissions govern it;
//     sending into a group still passes through the send paths
//     above like any chat.
//
// "Existing" is store.ChatKnownToTenant (cached_messages /
// chat_assignments / chat_sync_state for the exact tenant,
// connection, device, jid) plus, for embedded devices, the GOWA
// chat-storage row the embedded chat list is built from
// (VerifyEmbeddedChat). See ChatKnownToTenant for the stated limits
// (a remote-gateway chat Lite has never seen a message/assignment/
// sync row for reads as new).
//
// Embedded limit, stated plainly: embedded interactive sends keep
// the R15 existing-chat verification, so chats:create does NOT make
// a brand-new embedded chat sendable — with the permission the send
// still 404s exactly as before this change; without it, the same
// send now 403s first (the additional refusal is the only embedded
// behavior change). Opening truly-new embedded chats is a separate
// product decision, not smuggled in here. Remote devices are where
// chats:create actually opens the door: the gateway send itself
// creates the chat.

// ErrChatCreateForbidden is returned when a user without chats:create
// tries to send the first message to a chat the tenant has never
// talked to (HTTP 403 CHATS_CREATE_FORBIDDEN).
var ErrChatCreateForbidden = errors.New("lite service: starting a new conversation requires the chats:create permission")

// assertChatCreateAllowed is the chats:create gate for one user send
// to one resolved target. Permissions are re-read from the DB role
// (by user id), not taken from a session snapshot, so revoking
// chats:create takes effect on the next send — the same discipline
// as the device-grant re-check before the idempotency claim.
// Callers run it after tenancy resolution (404) and the device grant
// (403 DEVICE_FORBIDDEN), and before any idempotency claim, so a
// refused first send leaves no claim behind and the same key may
// dispatch once the permission is granted.
func (s *SendService) assertChatCreateAllowed(ctx context.Context, userID int64, tenantID string, target *ResolvedDevice, chatJID string) error {
	su, err := s.sessionUserForID(ctx, userID)
	if err != nil {
		return err
	}
	return assertChatCreatePermission(ctx, s.st, su, tenantID, target, chatJID,
		func() bool {
			return target.Embedded &&
				s.inbox.VerifyEmbeddedChat(ctx, target.StorageID, chatJID) == nil
		})
}

// assertChatCreatePermission is the shared core (send family +
// schedule creation). embeddedKnown, when non-nil, reports the
// embedded chat-storage proof of existence; schedule creation has no
// inbox service wired, so it passes nil and relies on Lite's own
// rows only (a chat-row-only embedded chat with no Lite row reads as
// new there — the documented schedule-side limit).
func assertChatCreatePermission(ctx context.Context, st *store.Store, su *store.SessionUser, tenantID string, target *ResolvedDevice, chatJID string, embeddedKnown func() bool) error {
	if HasPermission(su, "chats:create") {
		return nil
	}
	known, err := st.ChatKnownToTenant(ctx, tenantID, target.ConnectionID, target.StorageID, chatJID)
	if err != nil {
		return err
	}
	if known {
		return nil
	}
	if embeddedKnown != nil && embeddedKnown() {
		return nil
	}
	return ErrChatCreateForbidden
}
