package gomodule

import (
	"fmt"
	"maps"
	"strings"
)

// Sums are the lines of the go.sum and go.work.sum files go checks a module against, read by ParseSum and joined by
// Join: by each module version a line names, whether a line holds the module's zip and whether one holds its go.mod
// alone.
type Sums struct {
	zips   map[string]bool
	goMods map[string]bool
}

// ParseSum reads a go.sum or go.work.sum as the go command reads one, name being the file as its refusals name it:
// each line that isn't blank holds a module, its version, ending /go.mod for a line of its go.mod alone, and a hash. A
// line that doesn't, or whose version isn't a module version, starting with v and holding no other slash, is refused,
// naming the file and the line. The empty file holds no line.
func ParseSum(name string, content []byte) (Sums, error) {
	sums := Sums{zips: map[string]bool{}, goMods: map[string]bool{}}
	for index, line := range strings.Split(string(content), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 3 {
			return Sums{}, fmt.Errorf("%s line %d holds %d fields, and a line holds a module, its version and a hash",
				name, index+1, len(fields))
		}
		version, goModOnly := strings.CutSuffix(fields[1], "/go.mod")
		if !strings.HasPrefix(version, "v") || strings.Contains(version, "/") {
			return Sums{}, fmt.Errorf("%s line %d names the version %q, which isn't a module version: one starts with v "+
				"and holds no slash", name, index+1, fields[1])
		}
		if goModOnly {
			sums.goMods[sumKey(fields[0], version)] = true
			continue
		}
		sums.zips[sumKey(fields[0], version)] = true
	}
	return sums, nil
}

// sumKey is a module version as Sums holds it.
func sumKey(module string, version string) string {
	return module + " " + version
}

// Join is the lines of sums and other together, as go reads a module's line from any of the files it checks against.
func (sums Sums) Join(other Sums) Sums {
	joined := Sums{zips: map[string]bool{}, goMods: map[string]bool{}}
	for _, from := range []Sums{sums, other} {
		maps.Copy(joined.zips, from.zips)
		maps.Copy(joined.goMods, from.goMods)
	}
	return joined
}

// HoldsZip says whether a line holds the hash of module's zip at version, which go checks before it builds a package
// of the module.
func (sums Sums) HoldsZip(module string, version string) bool {
	return sums.zips[sumKey(module, version)]
}

// HoldsGoMod says whether a line holds the hash of module's go.mod at version, which go checks before it reads the
// module's requirements into its module graph.
func (sums Sums) HoldsGoMod(module string, version string) bool {
	return sums.goMods[sumKey(module, version)]
}
