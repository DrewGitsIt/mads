package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// FootprintBagCheck is the T3 job's cached result for one piece of work
// (docs/FOOTPRINT-DESIGN.md, P8): the name FastModel gave it and, for an
// "is it already in main?" card, the answer with one line of evidence. It
// has two lifetimes: the name describes the work, so it holds while the
// member tips are as they were (NameFreshFor), however often central moves;
// the answer and evidence are a claim about main, so they hold only while
// the tips AND the central tip are as they were (AnswerFreshFor). One row
// carries both: TipsHash covers both, CentralSHA belongs to the answer only
// (a name-only row stores it but nothing reads it).
type FootprintBagCheck struct {
	Repo   string `json:"repo"`    // absolute repo path
	BagKey string `json:"bag_key"` // the bag's root branch name
	// TipsHash is TipsHash(member tips) when checked: the name's key, and
	// half of the answer's.
	TipsHash string `json:"tips_hash"`
	// CentralSHA is the central branch's tip when the answer was checked;
	// the other half of the answer's key. The name ignores it.
	CentralSHA string `json:"central_sha"`
	Name       string `json:"name,omitempty"`
	// Answer is an Answer* const; "" for a name-only check.
	Answer    string    `json:"answer,omitempty"`
	Evidence  string    `json:"evidence,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
	// Model is the Fast Model that wrote it, for the record.
	Model string `json:"model,omitempty"`
}

// TipsHash is a stable digest of a bag's member branch -> tip sha map.
func TipsHash(tips map[string]string) string {
	names := make([]string, 0, len(tips))
	for b := range tips {
		names = append(names, b)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, b := range names {
		h.Write([]byte(b))
		h.Write([]byte{0})
		h.Write([]byte(tips[b]))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// NameFreshFor reports whether the name still describes a bag with these
// member tips. Central moving never stales it.
func (c FootprintBagCheck) NameFreshFor(tips map[string]string) bool {
	return c.Name != "" && c.TipsHash == TipsHash(tips)
}

// AnswerFreshFor reports whether the answer and evidence still hold for a bag
// with these member tips against this central tip.
func (c FootprintBagCheck) AnswerFreshFor(tips map[string]string, centralSHA string) bool {
	return c.Answer != "" && centralSHA != "" && c.CentralSHA == centralSHA && c.TipsHash == TipsHash(tips)
}

// Validate checks a check as the job submits it.
func (c FootprintBagCheck) Validate() *ValidationError {
	var v ValidationError
	if !filepath.IsAbs(c.Repo) {
		v.Add("repo", "must be an absolute path")
	}
	if strings.TrimSpace(c.BagKey) == "" {
		v.Add("bag_key", "required")
	}
	if c.TipsHash == "" {
		v.Add("tips_hash", "required")
	}
	if c.CentralSHA == "" {
		v.Add("central_sha", "required")
	}
	switch c.Answer {
	case "", AnswerYes, AnswerMostly, AnswerPartly, AnswerNo:
	default:
		v.Add("answer", "must be yes, mostly, partly or no")
	}
	if c.Name == "" && c.Answer == "" {
		v.Add("name", "a check needs a name or an answer")
	}
	if v.Empty() {
		return nil
	}
	return &v
}
