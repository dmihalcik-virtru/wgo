package jiracache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/atomicfile"
	"github.com/dmihalcik-virtru/wgo/internal/store"
)

// FieldsTTL is how long discovered field IDs are reused before discovery
// runs again: a site's field IDs practically never change.
const FieldsTTL = 7 * 24 * time.Hour

// Fields are a site's custom field IDs found by discovery, keyed like
// [jira.fields]. An empty ID was not found. TeamAssignmentVerified marks a
// team ID checked against the exact display name for the Jira write command;
// older read-only discovery also accepts a field named just "Team".
type Fields struct {
	StoryPoints            string `json:"story_points,omitempty"`
	Sprint                 string `json:"sprint,omitempty"`
	Team                   string `json:"team,omitempty"`
	EpicLink               string `json:"epic_link,omitempty"`
	TeamAssignmentVerified bool   `json:"team_assignment_verified,omitempty"`
}

type fieldsEntry struct {
	Site         string    `json:"site,omitempty"`
	Fields       Fields    `json:"fields"`
	DiscoveredAt time.Time `json:"discovered_at"`
}

// ReadFields returns the discovered field IDs, and whether they are younger
// than ttl. It never makes a network call.
func ReadFields(ttl time.Duration) (Fields, bool) {
	return ReadFieldsForSite("", ttl)
}

// ReadFieldsForSite reads discovered IDs only for site.
func ReadFieldsForSite(site string, ttl time.Duration) (Fields, bool) {
	path, err := fieldsPathForSite(site)
	if err != nil {
		return Fields{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logf("jira cache: read %s: %v", path, err)
		}
		return Fields{}, false
	}
	var e fieldsEntry
	if err := json.Unmarshal(data, &e); err != nil {
		logf("jira cache: corrupt entry %s: %v", path, err)
		return Fields{}, false
	}
	if e.Site != site || time.Since(e.DiscoveredAt) >= ttl {
		return Fields{}, false
	}
	return e.Fields, true
}

// WriteFields stores discovered field IDs, stamped now, atomically.
func WriteFields(f Fields) error {
	return WriteFieldsForSite("", f)
}

// WriteFieldsForSite stores discovered IDs under a site-specific cache key.
func WriteFieldsForSite(site string, f Fields) error {
	path, err := fieldsPathForSite(site)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(fieldsEntry{Site: site, Fields: f, DiscoveredAt: time.Now()}, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o644)
}

// fieldsPath is ~/.wgo/cache/jira/fields.json. No ticket key can collide
// with it: keys carry a dash and digits.
func fieldsPath() (string, error) {
	return fieldsPathForSite("")
}

func fieldsPathForSite(site string) (string, error) {
	s, err := store.New()
	if err != nil {
		return "", err
	}
	name := "fields.json"
	if site != "" {
		hash := sha256.Sum256([]byte(site))
		name = "fields-" + hex.EncodeToString(hash[:8]) + ".json"
	}
	return filepath.Join(s.BaseDir(), "cache", "jira", name), nil
}
