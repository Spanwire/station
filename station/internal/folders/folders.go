// Package folders compares folders by their names. It asks the disk nothing: whoever calls it resolves the links first.
package folders

import (
	"path/filepath"
	"strings"
)

// Within reports whether path is dir or lies below it.
func Within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}
