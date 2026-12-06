package steward

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The trees and commits the tests' histories hold. A commit names its tree and parents only by name, so the trees
// are never written: reading a commit's first parent reads nothing else.
var (
	exampleTree  = strings.Repeat("7e", 20)
	exampleBaseA = strings.Repeat("a1", 20)
	exampleBaseB = strings.Repeat("b2", 20)
)

// commitText is a commit's content as git writes it: its tree, its parents in order, its author and committer, and
// its message.
func commitText(message string, parents ...string) []byte {
	var text strings.Builder
	fmt.Fprintf(&text, "tree %s\n", exampleTree)
	for _, parent := range parents {
		fmt.Fprintf(&text, "parent %s\n", parent)
	}
	text.WriteString("author Example <example@example.com> 1764763200 +0000\n")
	text.WriteString("committer Example <example@example.com> 1764763200 +0000\n\n")
	text.WriteString(message + "\n")
	return []byte(text.String())
}

// deflated is text as zlib writes it, as git keeps a loose object and each pack entry.
func deflated(t *testing.T, text []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zlib.NewWriter(&buffer)
	if _, failure := writer.Write(text); failure != nil {
		t.Fatal(failure)
	}
	if failure := writer.Close(); failure != nil {
		t.Fatal(failure)
	}
	return buffer.Bytes()
}

// writeLoose writes a loose object of kind and content in a git directory's store, and answers its name.
func writeLoose(t *testing.T, gitDirectory string, kind objectKind, content []byte) string {
	t.Helper()
	name := objectName(kind, content)
	writeLooseAs(t, gitDirectory, name, []byte(fmt.Sprintf("%s %d\x00", objectKindWords[kind], len(content))), content)
	return name
}

// writeLooseAs writes a loose file under name holding header then content deflated, whatever name the content has.
func writeLooseAs(t *testing.T, gitDirectory string, name string, header []byte, content []byte) {
	t.Helper()
	path := filepath.Join(gitDirectory, "objects", name[:2], name[2:])
	if failure := os.MkdirAll(filepath.Dir(path), 0o755); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.WriteFile(path, deflated(t, slices.Concat(header, content)), 0o644); failure != nil {
		t.Fatal(failure)
	}
}

// packEntry is one entry a test writes in a pack: a whole object, or a delta of a base at an earlier entry of the
// same pack (offsetBase, its index) or of a base named anywhere (referenceBase).
type packEntry struct {
	kind    objectKind
	content []byte
	// name is the object the entry stands for, in the index, and the content a delta builds.
	name string
	// delta, when set, is written in place of content, of the base offsetBase or referenceBase names.
	delta         []byte
	offsetBase    int
	referenceBase string
	// distance, when set, is written as the offset delta's distance in place of the true one.
	distance *uint64
}

// packedTypeNumbers are each whole kind's type number in a pack.
var packedTypeNumbers = map[objectKind]byte{objectCommit: 1, objectTree: 2, objectBlob: 3, objectTag: 4}

// entryHeader is a pack entry's type and size: four bits of size in the first byte, seven in each after.
func entryHeader(typeNumber byte, size int) []byte {
	header := []byte{typeNumber<<4 | byte(size&0x0f)}
	size >>= 4
	for size > 0 {
		header[len(header)-1] |= 0x80
		header = append(header, byte(size&0x7f))
		size >>= 7
	}
	return header
}

// offsetDistance is an offset delta's distance back to its base, as git writes it.
func offsetDistance(distance uint64) []byte {
	encoded := []byte{byte(distance & 0x7f)}
	for distance >>= 7; distance > 0; distance >>= 7 {
		distance--
		encoded = append([]byte{0x80 | byte(distance&0x7f)}, encoded...)
	}
	return encoded
}

// deltaSize is a size as a delta's header writes it, seven bits a byte, least significant first.
func deltaSize(size int) []byte {
	encoded := []byte{}
	for {
		next := byte(size & 0x7f)
		size >>= 7
		if size == 0 {
			return append(encoded, next)
		}
		encoded = append(encoded, next|0x80)
	}
}

// deltaOf is a delta building target from base: a copy of the base's first copied bytes, then the rest of target
// inserted.
func deltaOf(base []byte, target []byte, copied int) []byte {
	delta := slices.Concat(deltaSize(len(base)), deltaSize(len(target)))
	// A copy from offset zero names no offset byte, and its size in one byte.
	delta = append(delta, 0x80|0x10, byte(copied))
	for rest := target[copied:]; len(rest) > 0; {
		inserted := min(len(rest), 0x7f)
		delta = append(delta, byte(inserted))
		delta = append(delta, rest[:inserted]...)
		rest = rest[inserted:]
	}
	return delta
}

// writePack writes a pack of entries and its version 2 index in a git directory's store. largeOffsets puts every
// offset in the index's table of large offsets, as git does for one past two gigabytes, so that path is read too.
func writePack(t *testing.T, gitDirectory string, entries []packEntry, largeOffsets bool) {
	t.Helper()
	pack := []byte("PACK")
	pack = binary.BigEndian.AppendUint32(pack, 2)
	pack = binary.BigEndian.AppendUint32(pack, uint32(len(entries)))
	offsets := make([]uint64, len(entries))
	for index, entry := range entries {
		offsets[index] = uint64(len(pack))
		switch {
		case entry.delta == nil:
			pack = append(pack, entryHeader(packedTypeNumbers[entry.kind], len(entry.content))...)
			pack = append(pack, deflated(t, entry.content)...)
		case entry.referenceBase != "":
			raw, _ := hex.DecodeString(entry.referenceBase)
			pack = append(pack, entryHeader(packedReferenceDelta, len(entry.delta))...)
			pack = append(pack, raw...)
			pack = append(pack, deflated(t, entry.delta)...)
		default:
			distance := offsets[index] - offsets[entry.offsetBase]
			if entry.distance != nil {
				distance = *entry.distance
			}
			pack = append(pack, entryHeader(packedOffsetDelta, len(entry.delta))...)
			pack = append(pack, offsetDistance(distance)...)
			pack = append(pack, deflated(t, entry.delta)...)
		}
	}
	packHash := sha1.Sum(pack)
	pack = append(pack, packHash[:]...)

	order := make([]int, len(entries))
	for index := range order {
		order[index] = index
	}
	slices.SortFunc(order, func(first int, second int) int { return strings.Compare(entries[first].name, entries[second].name) })
	index := slices.Concat(packIndexMagic, binary.BigEndian.AppendUint32(nil, 2))
	for byteValue := range 256 {
		counted := 0
		for _, position := range order {
			raw, _ := hex.DecodeString(entries[position].name)
			if int(raw[0]) <= byteValue {
				counted++
			}
		}
		index = binary.BigEndian.AppendUint32(index, uint32(counted))
	}
	for _, position := range order {
		raw, _ := hex.DecodeString(entries[position].name)
		index = append(index, raw...)
	}
	for range order {
		// The checksums of each entry's bytes are read by no reader here, and git checks them only when it copies.
		index = binary.BigEndian.AppendUint32(index, 0)
	}
	large := []byte{}
	for place, position := range order {
		if largeOffsets {
			index = binary.BigEndian.AppendUint32(index, 0x80000000|uint32(place))
			large = binary.BigEndian.AppendUint64(large, offsets[position])
			continue
		}
		index = binary.BigEndian.AppendUint32(index, uint32(offsets[position]))
	}
	index = append(index, large...)
	index = append(index, packHash[:]...)
	indexHash := sha1.Sum(index)
	index = append(index, indexHash[:]...)

	directory := filepath.Join(gitDirectory, "objects", "pack")
	if failure := os.MkdirAll(directory, 0o755); failure != nil {
		t.Fatal(failure)
	}
	stem := filepath.Join(directory, "pack-"+hex.EncodeToString(packHash[:]))
	if failure := os.WriteFile(stem+".pack", pack, 0o644); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.WriteFile(stem+".idx", index, 0o644); failure != nil {
		t.Fatal(failure)
	}
}

// expectFirstParent reads commit's first parent from gitDirectory and holds it to want, nil for none.
func expectFirstParent(t *testing.T, gitDirectory string, commit string, want *string) {
	t.Helper()
	parent, failure := readFirstParent(gitDirectory, commit)
	if failure != nil {
		t.Fatalf("reading %s: %v", commit, failure)
	}
	if (parent == nil) != (want == nil) || (parent != nil && *parent != *want) {
		t.Errorf("the first parent of %s is %v, want %v", commit, parent, want)
	}
}

// expectUnreadable holds reading commit's first parent to an error that says words.
func expectUnreadable(t *testing.T, gitDirectory string, commit string, words string) {
	t.Helper()
	parent, failure := readFirstParent(gitDirectory, commit)
	if failure == nil {
		t.Fatalf("reading %s answered the first parent %v, want an error saying %q", commit, parent, words)
	}
	if !strings.Contains(failure.Error(), words) {
		t.Errorf("reading %s answered %q, want it to say %q", commit, failure, words)
	}
	if strings.Contains(failure.Error(), gitDirectory) {
		t.Errorf("the error names a path on the machine: %q", failure)
	}
}

// TestReadsALooseCommit reads a loose commit's first parent, the first of two, and none of a commit with none.
func TestReadsALooseCommit(t *testing.T) {
	t.Parallel()
	gitDirectory := t.TempDir()
	merge := writeLoose(t, gitDirectory, objectCommit, commitText("Merge", exampleBaseA, exampleBaseB))
	root := writeLoose(t, gitDirectory, objectCommit, commitText("The first commit"))
	expectFirstParent(t, gitDirectory, merge, new(exampleBaseA))
	expectFirstParent(t, gitDirectory, root, nil)
}

// incompressible is bytes deflate can't shrink, so an entry holding them keeps its size in a pack.
func incompressible(size int) []byte {
	content := []byte{}
	for block := sha1.Sum([]byte("incompressible")); len(content) < size; block = sha1.Sum(block[:]) {
		content = append(content, block[:]...)
	}
	return content[:size]
}

// TestReadsAPackedCommit reads commits from a pack: one whole, one an offset delta of it written past a blob that puts
// its base more than one byte's distance back, and one a reference delta of that delta, so a chain of both kinds is
// followed, through an index with small offsets and one with large.
func TestReadsAPackedCommit(t *testing.T) {
	t.Parallel()
	whole := commitText("Whole", exampleBaseA)
	blob := incompressible(600)
	byOffset := commitText("Whole, as an offset delta", exampleBaseB)
	byReference := commitText("Whole, as a reference delta", exampleBaseA, exampleBaseB)
	// Each delta copies the tree line, which every commit here opens with, and inserts the rest.
	treeLine := len("tree ") + 40 + 1
	entries := []packEntry{
		{kind: objectCommit, content: whole, name: objectName(objectCommit, whole)},
		{kind: objectBlob, content: blob, name: objectName(objectBlob, blob)},
		{name: objectName(objectCommit, byOffset), delta: deltaOf(whole, byOffset, treeLine), offsetBase: 0},
		{name: objectName(objectCommit, byReference), delta: deltaOf(byOffset, byReference, treeLine),
			referenceBase: objectName(objectCommit, byOffset)},
	}
	for _, largeOffsets := range []bool{false, true} {
		t.Run(fmt.Sprintf("LargeOffsets%t", largeOffsets), func(t *testing.T) {
			t.Parallel()
			gitDirectory := t.TempDir()
			writePack(t, gitDirectory, entries, largeOffsets)
			expectFirstParent(t, gitDirectory, entries[0].name, new(exampleBaseA))
			expectFirstParent(t, gitDirectory, entries[2].name, new(exampleBaseB))
			expectFirstParent(t, gitDirectory, entries[3].name, new(exampleBaseA))
			expectUnreadable(t, gitDirectory, entries[1].name, "is a blob")
		})
	}
}

// TestReadsALinkedWorktreesObjects reads a commit through a linked worktree's git directory, whose objects are its
// repository's, named by commondir.
func TestReadsALinkedWorktreesObjects(t *testing.T) {
	t.Parallel()
	repository := t.TempDir()
	merge := writeLoose(t, repository, objectCommit, commitText("Merge", exampleBaseA))
	worktree := filepath.Join(repository, "worktrees", "side")
	if failure := os.MkdirAll(worktree, 0o755); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.WriteFile(filepath.Join(worktree, "commondir"), []byte("../..\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	expectFirstParent(t, worktree, merge, new(exampleBaseA))
}

// TestRefusesWhatDoesntRead answers an error for every history it can't read whole, never a first parent: a commit
// that isn't there, an object that isn't a commit, content that isn't what its name says, a loose file or a pack
// that doesn't read, and a chain of deltas that loops.
func TestRefusesWhatDoesntRead(t *testing.T) {
	t.Parallel()
	merge := commitText("Merge", exampleBaseA)
	mergeName := objectName(objectCommit, merge)
	treeLine := len("tree ") + 40 + 1
	cases := []struct {
		name   string
		write  func(t *testing.T, gitDirectory string) string
		saying string
	}{
		{name: "Missing", saying: "no loose object and no pack holds it", write: func(t *testing.T, gitDirectory string) string {
			writeLoose(t, gitDirectory, objectCommit, commitText("Another"))
			return mergeName
		}},
		{name: "NotACommit", saying: "is a blob", write: func(t *testing.T, gitDirectory string) string {
			return writeLoose(t, gitDirectory, objectBlob, []byte("hello\n"))
		}},
		{name: "ContentIsAnothers", saying: "holds content whose name is", write: func(t *testing.T, gitDirectory string) string {
			other := commitText("Another", exampleBaseB)
			writeLooseAs(t, gitDirectory, mergeName, []byte(fmt.Sprintf("commit %d\x00", len(other))), other)
			return mergeName
		}},
		{name: "SizeDisagrees", saying: "says 1 bytes", write: func(t *testing.T, gitDirectory string) string {
			writeLooseAs(t, gitDirectory, mergeName, []byte("commit 1\x00"), merge)
			return mergeName
		}},
		{name: "NotDeflated", saying: "isn't deflated", write: func(t *testing.T, gitDirectory string) string {
			path := filepath.Join(gitDirectory, "objects", mergeName[:2], mergeName[2:])
			if failure := os.MkdirAll(filepath.Dir(path), 0o755); failure != nil {
				t.Fatal(failure)
			}
			if failure := os.WriteFile(path, []byte("plain text"), 0o644); failure != nil {
				t.Fatal(failure)
			}
			return mergeName
		}},
		{name: "NotACommitsContent", saying: "doesn't start with its tree", write: func(t *testing.T, gitDirectory string) string {
			return writeLoose(t, gitDirectory, objectCommit, []byte("parent "+exampleBaseA+"\n\nNo tree\n"))
		}},
		{name: "IndexOfAnotherVersion", saying: "isn't a pack index of version 2", write: func(t *testing.T, gitDirectory string) string {
			writePack(t, gitDirectory, []packEntry{{kind: objectCommit, content: merge, name: mergeName}}, false)
			indexes, _ := filepath.Glob(filepath.Join(gitDirectory, "objects", "pack", "*.idx"))
			index, failure := os.ReadFile(indexes[0])
			if failure != nil {
				t.Fatal(failure)
			}
			binary.BigEndian.PutUint32(index[4:8], 3)
			if failure := os.WriteFile(indexes[0], index, 0o644); failure != nil {
				t.Fatal(failure)
			}
			return mergeName
		}},
		{name: "ReferenceDeltaOfItself", saying: "deeper than", write: func(t *testing.T, gitDirectory string) string {
			writePack(t, gitDirectory, []packEntry{
				{name: mergeName, delta: deltaOf(merge, merge, treeLine), referenceBase: mergeName},
			}, false)
			return mergeName
		}},
		{name: "OffsetDeltaOfItself", saying: "which is no earlier entry", write: func(t *testing.T, gitDirectory string) string {
			writePack(t, gitDirectory, []packEntry{
				{name: mergeName, delta: deltaOf(merge, merge, treeLine), distance: new(uint64(0))},
			}, false)
			return mergeName
		}},
		{name: "DeltaOfAMissingBase", saying: "the base ", write: func(t *testing.T, gitDirectory string) string {
			writePack(t, gitDirectory, []packEntry{
				{name: mergeName, delta: deltaOf(merge, merge, treeLine), referenceBase: exampleBaseB},
			}, false)
			return mergeName
		}},
	}
	for _, given := range cases {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			gitDirectory := t.TempDir()
			commit := given.write(t, gitDirectory)
			expectUnreadable(t, gitDirectory, commit, given.saying)
		})
	}
}

// TestApplyDeltaHoldsItsBounds refuses a delta that reaches past its base, builds other than the size it says, or
// holds the reserved instruction, and builds one that copies and inserts.
func TestApplyDeltaHoldsItsBounds(t *testing.T) {
	t.Parallel()
	base := []byte("0123456789")
	built, failure := applyDelta(base, deltaOf(base, []byte("01234abc"), 5))
	if failure != nil || string(built) != "01234abc" {
		t.Errorf("the delta built %q, %v, want 01234abc", built, failure)
	}
	for _, given := range []struct {
		name   string
		delta  []byte
		saying string
	}{
		{"BaseSizeDisagrees", slices.Concat(deltaSize(9), deltaSize(1), []byte{1, 'a'}), "base of 9 bytes"},
		{"CopyPastTheBase", slices.Concat(deltaSize(10), deltaSize(20), []byte{0x80 | 0x01 | 0x10, 5, 10}), "reaches past its base"},
		{"BuildsShort", slices.Concat(deltaSize(10), deltaSize(3), []byte{1, 'a'}), "says 3 bytes and builds 1"},
		{"InsertsPastItsSize", slices.Concat(deltaSize(10), deltaSize(1), []byte{2, 'a', 'b'}), "builds past the size"},
		{"ReservedInstruction", slices.Concat(deltaSize(10), deltaSize(1), []byte{0}), "reserves"},
		{"CutOff", deltaSize(10), "cut off"},
	} {
		if _, failure := applyDelta(base, given.delta); failure == nil || !strings.Contains(failure.Error(), given.saying) {
			t.Errorf("%s: answered %v, want an error saying %q", given.name, failure, given.saying)
		}
	}
}
