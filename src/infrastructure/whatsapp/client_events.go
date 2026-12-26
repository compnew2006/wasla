package whatsapp

import (
	"context"
	"sync"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/sirupsen/logrus"
	"go.mau.fi/whatsmeow"
)

// extraEventHandlers are Lite-side sinks registered by the embedding
// app (cmd/rest.go registers the Lite event ingest here). They run
// AFTER GOWA's own event handling, must return immediately, and must
// never block the event loop — whatsmeow calls handlers synchronously
// in the dispatching goroutine, so a slow handler stalls the socket.
// A panicking handler is recovered and logged, never propagated.
var (
	extraEventHandlersMu sync.RWMutex
	extraEventHandlers   []func(*whatsmeow.Client, any)
)

// RegisterExtraEventHandler registers an additional event sink. Wiring
// only: the sink owns its own bounded async work.
func RegisterExtraEventHandler(fn func(*whatsmeow.Client, any)) {
	if fn == nil {
		return
	}
	extraEventHandlersMu.Lock()
	defer extraEventHandlersMu.Unlock()
	extraEventHandlers = append(extraEventHandlers, fn)
}

func runExtraEventHandlers(client *whatsmeow.Client, evt any) {
	extraEventHandlersMu.RLock()
	handlers := append([]func(*whatsmeow.Client, any){}, extraEventHandlers...)
	extraEventHandlersMu.RUnlock()
	for _, fn := range handlers {
		func() {
			defer func() {
				if r := recover(); r != nil {
					logrus.Warnf("extra event handler panicked: %v", r)
				}
			}()
			fn(client, evt)
		}()
	}
}

// Install the optional call handler first so a call is addressable by the
// time GOWA publishes call.offer. Never hook a running or reconnecting client.
func (m *DeviceManager) registerHandlers(client *whatsmeow.Client) *VoiceCalls {
	var calls *VoiceCalls
	if config.WhatsappVoIPEnabled {
		calls = newVoiceCalls(client)
	}
	client.AddEventHandler(m.eventHandler(client))
	return calls
}

// Startup reconciliation moves the same client and its already installed hooks.
// Caller holds m.mu.
func (m *DeviceManager) moveClientLocked(dst, src *DeviceInstance) {
	src.mu.Lock()
	client, calls := src.client, src.calls
	src.calls = nil
	src.mu.Unlock()
	dst.setClient(client, calls)
	dst.UpdateStateFromClient()
	m.attachClientLocked(dst, client)
	src.ResetClient()
}

// Resolve ownership at admission: a startup client can move into a persisted slot.
// No registry lock is held while handlers perform network, storage or websocket work.
func (m *DeviceManager) eventHandler(client *whatsmeow.Client) func(any) {
	return func(evt any) {
		if owner := m.eventOwner(client); owner != nil {
			handleClientEvent(context.Background(), owner, client, evt)
			runExtraEventHandlers(client, evt)
		}
	}
}

func (m *DeviceManager) eventOwner(client *whatsmeow.Client) *DeviceInstance {
	if client == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var owner *DeviceInstance
	for _, instance := range m.devices {
		if instance != nil && instance.GetClient() == client {
			if owner != nil {
				return nil
			}
			owner = instance
		}
	}
	if m.transient != nil && m.transient.GetClient() == client {
		if owner != nil {
			return nil
		}
		owner = m.transient
	}
	return owner
}

// Caller holds m.mu before taking any instance lock.
func (m *DeviceManager) attachClientLocked(instance *DeviceInstance, client *whatsmeow.Client) {
	if m.transient != nil && m.transient != instance && client != nil && m.transient.GetClient() == client {
		m.transient.ResetClient()
		m.transient = nil
	}
	if instance.GetClient() != client {
		instance.SetClient(client)
		instance.UpdateStateFromClient()
	}
	instance.SetOnLoggedOut(func(deviceID string) {
		if deviceID == "" {
			m.mu.Lock()
			if m.transient != instance {
				m.mu.Unlock()
				return
			}
			jid := storeIdentity(instance)
			instance.ResetClient()
			m.transient = nil
			m.mu.Unlock()
			if err := m.deleteStoreRowsForJID(context.Background(), jid, true); err != nil {
				logrus.WithError(err).Warn("[REMOTE_LOGOUT] transient cleanup failed")
			}
			return
		}
		// A queued logout belongs to this slot and client, not a later owner
		// of the same alias. Never resolve it again after doing store I/O.
		if current, _ := m.GetDevice(deviceID); current != instance || instance.GetClient() != client {
			return
		}
		if err := m.clearDeviceSession(context.Background(), instance, client, false); err != nil {
			logrus.WithError(err).Warnf("[REMOTE_LOGOUT] keep-slot cleanup failed for %s", deviceID)
		}
	})
}
