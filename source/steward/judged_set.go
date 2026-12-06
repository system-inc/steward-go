package steward

import (
	"os"
	"path/filepath"
)

// pathStillExists says whether name, a path relative to tree's root with forward slashes, is still there as a file,
// directory or link, read through a handle rooted at the tree so a link is judged by its own name. A name that is no
// relative path is never in the tree, and neither is one that can't be read there, so it never answers an error.
func pathStillExists(tree string, name string) (bool, error) {
	if !isRelativePath(name) {
		return false, nil
	}
	root, failure := os.OpenRoot(tree)
	if failure != nil {
		return false, nil
	}
	defer root.Close() // Ignored: the handle was only read through.
	_, failure = root.Lstat(filepath.FromSlash(name))
	return failure == nil, nil
}
