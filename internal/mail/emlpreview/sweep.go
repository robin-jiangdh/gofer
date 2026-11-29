package emlpreview

import (
	"context"
	"os"
	"time"
)

// RunSweeper blocks until cancellation and never closes the service root.
// Only exact nonce directories are eligible; symlinks and build names are not.
func (s *Service) RunSweeper(ctx context.Context) {
	if !s.config.Enabled {
		return
	}
	ticker := time.NewTicker(s.config.SweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.Sweep(); err != nil {
				logFailure("sweep", err)
			}
		}
	}
}

// Sweep removes expired nonce directories and old incomplete/corrupt nonce
// directories. It neither follows symlinks nor visits any non-nonce entry.
func (s *Service) Sweep() error {
	if !s.config.Enabled {
		return nil
	}
	f, err := s.root.Open(".")
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return err
	}
	now := s.now()
	for _, entry := range entries {
		name := entry.Name()
		if !noncePattern.MatchString(name) || !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := s.root.Lstat(name)
		if err != nil {
			logFailure("sweep stat", err)
			continue
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		dir, err := s.root.OpenRoot(name)
		if err != nil {
			logFailure("sweep open", err)
			continue
		}
		m, err := readManifest(dir)
		_ = dir.Close()
		expired := !now.Before(m.ExpiresAt)
		if err != nil {
			logFailure("sweep manifest", err)
			expired = now.Sub(info.ModTime()) > s.config.TTL
		}
		if expired {
			if err := s.root.RemoveAll(name); err != nil {
				logFailure("sweep remove", err)
			}
		}
	}
	return nil
}
