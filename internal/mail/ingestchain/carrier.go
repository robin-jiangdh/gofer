package ingestchain

import "strings"

// CarrierEntry retains the provenance of a reference seed or Apollo row.
type CarrierEntry struct {
	Key     string `json:"key"`
	Carrier string `json:"carrier"`
	Source  string `json:"source"`
}

// CarrierTable prioritizes exact senders over domains. The reference defines
// no additional special-case fallback; an unmatched sender stays NONE.
type CarrierTable struct {
	BySender map[string]CarrierEntry
	ByDomain map[string]CarrierEntry
}

// DefaultCarrierTable ports only the five reference seed rows. Domains start
// empty so no mapping is guessed before Apollo supplies it.
func DefaultCarrierTable() *CarrierTable {
	t := &CarrierTable{BySender: make(map[string]CarrierEntry), ByDomain: make(map[string]CarrierEntry)}
	for _, row := range []CarrierEntry{
		{"donotreply.tsl@acgishipping.com", "tsline", "handler:donotreply.tsl"},
		{"danny.fytinc@gmail.com", "fytinc", "TagProcessor.handle"},
		{"tarapdus@cs.com", "pdus", "TagProcessor.handle"},
		{"jingpdus@cs.com", "pdus", "TagProcessor.handle"},
		{"wyzj-mzfx2@i.sinotrans.com", "mingzhou", "TagProcessor.handle"},
	} {
		t.BySender[row.Key] = row
	}
	return t
}

func lower(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Decide returns NONE and false on a miss; callers record that decision in
// subject.json rather than rejecting the message.
func (t *CarrierTable) Decide(sender string) (string, bool) {
	sender = lower(sender)
	if row, ok := t.BySender[sender]; ok && row.Carrier != "" {
		return row.Carrier, true
	}
	if at := strings.LastIndexByte(sender, '@'); at >= 0 {
		if row, ok := t.ByDomain[sender[at+1:]]; ok && row.Carrier != "" {
			return row.Carrier, true
		}
	}
	return "NONE", false
}

// AddSender loads an exact sender row with a normalized key.
func (t *CarrierTable) AddSender(sender, carrier, source string) {
	if t.BySender == nil {
		t.BySender = make(map[string]CarrierEntry)
	}
	key := lower(sender)
	t.BySender[key] = CarrierEntry{Key: key, Carrier: carrier, Source: source}
}

// AddDomain loads a domain row with a normalized key.
func (t *CarrierTable) AddDomain(domain, carrier, source string) {
	if t.ByDomain == nil {
		t.ByDomain = make(map[string]CarrierEntry)
	}
	key := lower(domain)
	t.ByDomain[key] = CarrierEntry{Key: key, Carrier: carrier, Source: source}
}
