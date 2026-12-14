// Package state implements the virtual life state machine, transactional state storage, and cross-platform writer locks.
package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
)

// ErrStoredState indicates a stored transaction could not be loaded or committed.
var ErrStoredState = errors.New("core state is unavailable")

// RequestReceipt stores an idempotent response bound to its request fingerprint.
type RequestReceipt struct {
	Fingerprint string         `json:"fingerprint"`
	Response    map[string]any `json:"response"`
}

// Transaction holds per-(character_id, owner_id) state, idempotency receipts, and delivery records.
type Transaction struct {
	State             map[string]any            `json:"state"`
	Requests          map[string]RequestReceipt `json:"requests"`
	Deliveries        map[string]map[string]any `json:"deliveries"`
	PendingDeliveryID *string                   `json:"pending_delivery_id"`
}

// NewTransaction initializes an empty Transaction with non-nil maps.
func NewTransaction() *Transaction {
	return &Transaction{
		State:      make(map[string]any),
		Requests:   make(map[string]RequestReceipt),
		Deliveries: make(map[string]map[string]any),
	}
}

// Read implements LifeStateStore.
func (t *Transaction) Read() map[string]any {
	if t.State == nil {
		return make(map[string]any)
	}
	return t.State
}

// Write implements LifeStateStore.
func (t *Transaction) Write(s map[string]any) {
	t.State = s
}

type storedTransactionRecord struct {
	Version           int                       `json:"version"`
	State             map[string]any            `json:"state"`
	Requests          map[string]RequestReceipt `json:"requests"`
	Deliveries        map[string]map[string]any `json:"deliveries"`
	PendingDeliveryID *string                   `json:"pending_delivery_id"`
}

type bucketKey struct {
	characterID string
	ownerID     string
}

// StateStorage provides per-(character_id, owner_id) locked atomic JSON persistence.
type StateStorage struct {
	cfg     *config.ServiceConfig
	guardMu sync.Mutex
	locks   map[bucketKey]*sync.Mutex
}

// NewStateStorage creates a StateStorage for the given ServiceConfig.
func NewStateStorage(cfg *config.ServiceConfig) *StateStorage {
	locks := make(map[bucketKey]*sync.Mutex)
	for ownerID, owner := range cfg.Owners {
		for _, cid := range owner.CharacterIDs {
			locks[bucketKey{characterID: cid, ownerID: ownerID}] = &sync.Mutex{}
		}
	}
	return &StateStorage{
		cfg:   cfg,
		locks: locks,
	}
}

func (s *StateStorage) bucketLock(characterID, ownerID string) *sync.Mutex {
	k := bucketKey{characterID: characterID, ownerID: ownerID}
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	mu, ok := s.locks[k]
	if !ok {
		mu = &sync.Mutex{}
		s.locks[k] = mu
	}
	return mu
}

func (s *StateStorage) statePath(characterID, ownerID string) (string, error) {
	p, err := s.cfg.ManagedPath("states", characterID, ownerID, "life_state.json")
	if err != nil {
		return "", fmt.Errorf("%w: state path is unavailable", ErrStoredState)
	}
	return p, nil
}

// WithTransaction acquires the (characterID, ownerID) bucket lock, loads the transaction,
// invokes fn, and releases the lock. Call Commit inside fn when mutating state.
func (s *StateStorage) WithTransaction(characterID, ownerID string, fn func(tx *Transaction) error) error {
	mu := s.bucketLock(characterID, ownerID)
	mu.Lock()
	defer mu.Unlock()

	tx, err := s.loadUnlocked(characterID, ownerID)
	if err != nil {
		return err
	}
	return fn(tx)
}

func (s *StateStorage) loadUnlocked(characterID, ownerID string) (*Transaction, error) {
	path, err := s.statePath(characterID, ownerID)
	if err != nil {
		return nil, err
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return NewTransaction(), nil
		}
		return nil, fmt.Errorf("%w: stored state is unreadable", ErrStoredState)
	}
	rawBytes = bytes.TrimPrefix(rawBytes, []byte{0xEF, 0xBB, 0xBF})

	var rec storedTransactionRecord
	if err := json.Unmarshal(rawBytes, &rec); err != nil {
		return nil, fmt.Errorf("%w: stored state is unreadable", ErrStoredState)
	}
	if rec.Version != 1 || rec.State == nil || rec.Requests == nil || rec.Deliveries == nil {
		return nil, fmt.Errorf("%w: invalid transaction record", ErrStoredState)
	}
	if rec.PendingDeliveryID != nil {
		deliv, ok := rec.Deliveries[*rec.PendingDeliveryID]
		if !ok || deliv == nil {
			return nil, fmt.Errorf("%w: invalid pending_delivery_id", ErrStoredState)
		}
		status, _ := deliv["status"].(string)
		if status != "RESERVED" && status != "UNKNOWN" {
			return nil, fmt.Errorf("%w: invalid pending delivery status", ErrStoredState)
		}
	}
	return &Transaction{
		State:             rec.State,
		Requests:          rec.Requests,
		Deliveries:        rec.Deliveries,
		PendingDeliveryID: rec.PendingDeliveryID,
	}, nil
}

// Commit atomically persists tx to <data_dir>/states/<char>/<owner>/life_state.json.
// Must be called while holding the bucket lock (inside WithTransaction).
func (s *StateStorage) Commit(characterID, ownerID string, tx *Transaction) error {
	path, err := s.statePath(characterID, ownerID)
	if err != nil {
		return err
	}
	rec := storedTransactionRecord{
		Version:           1,
		State:             tx.State,
		Requests:          tx.Requests,
		Deliveries:        tx.Deliveries,
		PendingDeliveryID: tx.PendingDeliveryID,
	}
	if rec.State == nil {
		rec.State = make(map[string]any)
	}
	if rec.Requests == nil {
		rec.Requests = make(map[string]RequestReceipt)
	}
	if rec.Deliveries == nil {
		rec.Deliveries = make(map[string]map[string]any)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return fmt.Errorf("%w: %v", ErrStoredState, err)
	}
	if err := media.WriteBytesAtomic(path, buf.Bytes()); err != nil {
		return fmt.Errorf("%w: state transaction could not be committed", ErrStoredState)
	}
	return nil
}
