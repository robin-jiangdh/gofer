package ingestchain

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Golden contains expected content and canonical subject hashes and carrier.
type Golden struct {
	ContentHash string `json:"content_hash"`
	SubjectHash string `json:"subject_hash"`
	Carrier     string `json:"carrier"`
}

// ShadowResult identifies a sink call's content and canonical subject hashes.
type ShadowResult struct {
	UID         uint32 `json:"uid"`
	QQID        string `json:"qq_email_id"`
	ContentHash string `json:"content_hash"`
	SubjectHash string `json:"subject_hash"`
	Carrier     string `json:"carrier"`
	Dir         string `json:"dir"`
}

// Diff describes one mismatching field, including a missing golden entry.
type Diff struct {
	UID      uint32 `json:"uid"`
	QQID     string `json:"qq_email_id"`
	Field    string `json:"field"`
	Expected string `json:"expected"`
	Got      string `json:"got"`
}

// Report preserves the reference shadow reporting shape.
type Report struct {
	Compared int      `json:"compared"`
	Diffs    []Diff   `json:"diffs"`
	Errors   []string `json:"errors,omitempty"`
}

// NewShadow confines both archives to the caller-owned temporary root. It
// accepts no object-store injection, so production stores cannot be invoked.
func NewShadow(cfg Config, remoteName string, fetcher BodyFetcher, validity ValidityProvider, temporaryRoot string) (*ChainSink, error) {
	if temporaryRoot == "" {
		return nil, fmt.Errorf("shadow temporary root is required")
	}
	cfg.DiskRoot = filepath.Join(temporaryRoot, "disk")
	cfg.OSSMirrorRoot = filepath.Join(temporaryRoot, "mirror")
	s, err := NewWithDependencies(Dependencies{Config: cfg, RemoteName: remoteName, Fetcher: fetcher, Validity: validity, Objects: &LocalObjectStore{Root: cfg.OSSMirrorRoot}})
	if err != nil {
		return nil, err
	}
	s.shadow = true
	return s, nil
}

// RunShadow compares content, canonical subject, and carrier values against
// golden, using result QQIDs as keys.
func RunShadow(ctx context.Context, sink *ChainSink, messages []storage.SyncMessage, golden map[string]Golden) *Report {
	report := &Report{}
	if sink == nil || !sink.shadow {
		report.Errors = append(report.Errors, "a shadow sink is required")
		return report
	}
	for _, m := range messages {
		result, err := sink.Process(ctx, m)
		if err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("uid %d: %v", m.RemoteUID, err))
			continue
		}
		report.Compared++
		g, ok := golden[result.QQID]
		if !ok {
			report.Diffs = append(report.Diffs, Diff{UID: result.UID, QQID: result.QQID, Field: "golden", Expected: "present", Got: "missing"})
			continue
		}
		for _, field := range []struct{ name, want, got string }{
			{"content_hash", g.ContentHash, result.ContentHash}, {"subject_hash", g.SubjectHash, result.SubjectHash}, {"carrier", g.Carrier, result.Carrier},
		} {
			if field.want != field.got {
				report.Diffs = append(report.Diffs, Diff{UID: result.UID, QQID: result.QQID, Field: field.name, Expected: field.want, Got: field.got})
			}
		}
	}
	return report
}

func hashBytes(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
