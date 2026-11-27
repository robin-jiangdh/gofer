package ingestchain

import "testing"

func TestCarrierSeedsPriorityNormalizationAndMiss(t *testing.T) {
	table := DefaultCarrierTable()
	if len(table.BySender) != 5 || len(table.ByDomain) != 0 {
		t.Fatal("invented or missing seeds")
	}
	seeds := []CarrierEntry{
		{"donotreply.tsl@acgishipping.com", "tsline", "handler:donotreply.tsl"},
		{"danny.fytinc@gmail.com", "fytinc", "TagProcessor.handle"},
		{"tarapdus@cs.com", "pdus", "TagProcessor.handle"},
		{"jingpdus@cs.com", "pdus", "TagProcessor.handle"},
		{"wyzj-mzfx2@i.sinotrans.com", "mingzhou", "TagProcessor.handle"},
	}
	for _, want := range seeds {
		if got := table.BySender[want.Key]; got != want {
			t.Fatalf("seed=%+v want=%+v", got, want)
		}
	}
	table.AddDomain(" ACGISHIPPING.COM ", "domain", "invented test row")
	if got, ok := table.Decide(" DONOTREPLY.TSL@ACGISHIPPING.COM "); !ok || got != "tsline" {
		t.Fatal("exact sender lost priority")
	}
	if got, ok := table.Decide("other@acgishipping.com"); !ok || got != "domain" {
		t.Fatal("domain not applied")
	}
	table.AddSender(" Other@ACGISHIPPING.COM ", "exact", "invented")
	if got, ok := table.Decide("other@acgishipping.com"); !ok || got != "exact" {
		t.Fatal("sender load normalization")
	}
	if got, ok := table.Decide("unknown@example.com"); ok || got != "NONE" {
		t.Fatal("invented carrier fallback")
	}
}
