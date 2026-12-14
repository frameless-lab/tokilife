package media

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"regexp"
	"sync"
)

const opaqueMaxEntries = 4000

var opaqueIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// OpaqueRecord maps an unguessable 32-hex token to its delivery target.
type OpaqueRecord struct {
	CharacterID string `json:"character_id"`
	OwnerID     string `json:"owner_id"`
	ItemID      string `json:"item_id"`
	DeliveryID  string `json:"delivery_id"`
}

type opaqueFilePayload struct {
	Version int                     `json:"version"`
	Items   map[string]OpaqueRecord `json:"items"`
}

// OpaqueMediaStore persists 32-hex opaque media tokens with rolling eviction.
type OpaqueMediaStore struct {
	path  string
	mu    sync.Mutex
	order []string
}

// NewOpaqueMediaStore creates an OpaqueMediaStore backed by storePath.
func NewOpaqueMediaStore(storePath string) *OpaqueMediaStore {
	return &OpaqueMediaStore{path: storePath}
}

func (s *OpaqueMediaStore) readUnlocked() map[string]OpaqueRecord {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return make(map[string]OpaqueRecord)
	}
	var payload opaqueFilePayload
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Items == nil {
		return make(map[string]OpaqueRecord)
	}
	return payload.Items
}

// Issue allocates a new 32-hex token and returns the /v1/media/<token> URL path.
func (s *OpaqueMediaStore) Issue(characterID, ownerID, itemID, deliveryID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	items := s.readUnlocked()
	// Rebuild order list with any existing keys we don't track yet.
	if len(s.order) == 0 && len(items) > 0 {
		for k := range items {
			s.order = append(s.order, k)
		}
	}

	var token string
	for {
		var buf [16]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return "", err
		}
		token = hex.EncodeToString(buf[:])
		if _, exists := items[token]; !exists {
			break
		}
	}

	items[token] = OpaqueRecord{
		CharacterID: characterID,
		OwnerID:     ownerID,
		ItemID:      itemID,
		DeliveryID:  deliveryID,
	}
	s.order = append(s.order, token)

	if len(items) > opaqueMaxEntries {
		keep := make(map[string]OpaqueRecord, opaqueMaxEntries)
		newOrder := make([]string, 0, opaqueMaxEntries)
		start := len(s.order) - opaqueMaxEntries
		if start < 0 {
			start = 0
		}
		for _, k := range s.order[start:] {
			if rec, ok := items[k]; ok {
				keep[k] = rec
				newOrder = append(newOrder, k)
			}
		}
		items = keep
		s.order = newOrder
	}

	data, err := json.Marshal(opaqueFilePayload{
		Version: 1,
		Items:   items,
	})
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	if err := WriteBytesAtomic(s.path, data); err != nil {
		return "", err
	}
	return "/v1/media/" + token, nil
}

// Lookup resolves an opaque 32-hex ID to its OpaqueRecord, or nil if invalid/absent.
func (s *OpaqueMediaStore) Lookup(opaqueID string) *OpaqueRecord {
	if !opaqueIDRe.MatchString(opaqueID) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	items := s.readUnlocked()
	rec, ok := items[opaqueID]
	if !ok {
		return nil
	}
	cp := rec
	return &cp
}
