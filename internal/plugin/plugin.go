// Package plugin writes the factory's embedded Claude Code plugin to disk for
// one repo, with the repo's own skill overrides from .factory/skills/<name>/
// laid over the shipped skills.
package plugin

import (
	"io/fs"
	"os"
	"path/filepath"

	factory "github.com/ericschaal/factory"
	"github.com/ericschaal/factory/internal/config"
)

// Materialize writes the plugin for a repo and returns its directory.
func Materialize(repoName, repoPath string) (string, error) {
	dir := filepath.Join(config.Home(), "plugin", repoName)
	return dir, Write(dir, repoPath)
}

// Write materializes a private copy for a one-off image build.
func Write(dir, repoPath string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	err := fs.WalkDir(factory.Plugin, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, p)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := fs.ReadFile(factory.Plugin, p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		return err
	}
	over := filepath.Join(repoPath, ".factory", "skills")
	entries, err := os.ReadDir(over)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		src := filepath.Join(over, e.Name())
		dst := filepath.Join(dir, "skills", e.Name())
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
			return err
		}
	}
	return nil
}
