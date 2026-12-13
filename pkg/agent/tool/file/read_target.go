package file

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"loop/pkg/domain/ignore"
	"loop/pkg/domain/limits"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/storage"
)

var candidateFileExts = [...]string{".go", ".py", ".ts", ".js", ".tsx", ".jsx", ".json", ".md", ".yaml", ".yml"}

func suggestNearbyFile(safePath, workspaceRoot string) string {
	for _, ext := range candidateFileExts {
		candidate := safePath + ext
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			if rel, err := filepath.Rel(workspaceRoot, candidate); err == nil && rel != "" {
				return rel
			}
			return filepath.Base(candidate)
		}
	}
	return ""
}

func resolveReadTarget(ctx domaintool.AgentContext, target string) (string, os.FileInfo, error) {
	path, err := safeReadPath(ctx, target)
	if err != nil {
		return "", nil, err
	}
	root := ctx.GetWorkspaceRoot()
	if ignore.HasComponent(path, root, false) {
		return path, nil, fmt.Errorf("cannot read: path '%s' is inside a dependency or ignored folder (venv, node_modules, etc.)", target)
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			if hint := suggestNearbyFile(path, root); hint != "" {
				return path, nil, fmt.Errorf("failed to read file info (found '%s'): %w", hint, err)
			}
		}
		return path, nil, fmt.Errorf("failed to read file info: %w", err)
	}
	return path, info, nil
}

// ReadResultCurrent checks a cached read without observing source for the model.
func (t *readTool) ReadResultCurrent(ctx context.Context, exec domaintool.AgentContext, arguments, target, revision string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	path, info, err := resolveReadTarget(exec, ExtractFilePath(arguments))
	if err != nil || path != target || !info.Mode().IsRegular() || info.Size() > int64(limits.For(exec).MaxReadFileBytes) {
		return false, ctx.Err()
	}
	unlock, err := LockPathContext(ctx, path)
	if err != nil {
		return false, err
	}
	defer unlock()
	data, err := storage.ReadFileContext(ctx, path, int64(limits.For(exec).MaxReadFileBytes))
	if err != nil {
		return false, ctx.Err()
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)) == revision, nil
}
