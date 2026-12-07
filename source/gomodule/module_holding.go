package gomodule

import "strings"

// Modules are a project's modules, each one's directory by its module path, among which an import path is resolved.
type Modules map[string]string

// ModuleHolding is the path of the module that holds importPath, as the go command resolves an import path: the
// longest module path that is the import path or a prefix of it ending at a slash, so example.com/tools holds
// example.com/tools/linter and never example.com/toolsmith. It says false when no module holds it.
func (modules Modules) ModuleHolding(importPath string) (string, bool) {
	longest := ""
	for modulePath := range modules {
		if (importPath == modulePath || strings.HasPrefix(importPath, modulePath+"/")) && len(modulePath) > len(longest) {
			longest = modulePath
		}
	}
	return longest, longest != ""
}
