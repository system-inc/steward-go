package steward

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
)

// deltaChainDeepest bounds how many deltas a read follows to reach an object's whole content. Git writes no
// chain deeper than 4095, pack.depth's ceiling, and a chain that loops, such as a ref-delta whose base is
// itself, would otherwise hold the read forever.
const deltaChainDeepest = 4095

// objectBytesMost bounds an object's content and each delta's, so a history naming a huge object can't take
// the steward's memory. A commit, and any object git keeps a commit as a delta of, is far smaller.
const objectBytesMost = 64 << 20

// packIndexMagic opens a pack index of version 2 or later, which version 1 never does.
var packIndexMagic = []byte{0xff, 't', 'O', 'c'}

// packIndexHeaderBytes is a version 2 pack index's magic, version and fan-out table: what comes before its names.
const packIndexHeaderBytes = 8 + 256*4

// objectKind is what an object holds, as git's own types say it.
type objectKind string

// The kinds of object a history holds.
const (
	objectCommit objectKind = "Commit"
	objectTree   objectKind = "Tree"
	objectBlob   objectKind = "Blob"
	objectTag    objectKind = "Tag"
)

// objectKindWords are each kind as a loose object's header spells it, which is also what its name is hashed over.
var objectKindWords = map[objectKind]string{objectCommit: "commit", objectTree: "tree", objectBlob: "blob", objectTag: "tag"}

// packedKinds are each whole object's kind by the type number a pack entry carries. 6 and 7 are deltas, read
// apart, and 5 is held by no object.
var packedKinds = map[byte]objectKind{1: objectCommit, 2: objectTree, 3: objectBlob, 4: objectTag}

// The type numbers of a pack entry that is a delta: of a base at an earlier offset in the same pack, or of a base
// named by its object name, anywhere in the store.
const (
	packedOffsetDelta    = 6
	packedReferenceDelta = 7
)

// errorObjectMissing says no loose object and no pack holds the object asked for, in the store or its alternates.
var errorObjectMissing = fmt.Errorf("no loose object and no pack holds it: %w", fs.ErrNotExist)

// The modes a tree records an entry under that a reader tells apart: a submodule's pin, which names a commit of
// another repository, and a tree, which git writes with no leading zero.
const (
	gitlinkMode = "160000"
	treeMode    = "40000"
)

// isTreeMode says whether a mode is a tree's, as git writes it now or with the leading zero some old trees hold.
func isTreeMode(mode string) bool {
	return mode == treeMode || mode == "0"+treeMode
}

// readFirstParent reads the commit named from the objects of the git directory, with no git on the machine, and
// answers its first parent, nil for a commit with none. It answers an error for anything it can't read whole,
// never a guess: an object that isn't there, isn't a commit, or whose content isn't what its name says.
func readFirstParent(gitDirectory string, commit string) (*string, error) {
	read, failure := newObjectStore(gitDirectory).readCommit(commit)
	if failure != nil {
		return nil, failure
	}
	if len(read.parents) == 0 {
		return nil, nil
	}
	return new(read.parents[0]), nil
}

// commitObject is what a commit's content says: its tree, its parents in order, when it was committed, and its
// message.
type commitObject struct {
	tree    string
	parents []string
	// committed is the committer's time in seconds since 1970, nil when the commit holds no committer line whose
	// time reads.
	committed *int64
	// message is everything after the blank line that ends the headers, as git keeps it.
	message string
}

// readCommit reads the commit named and what its content says, an error for an object that isn't a commit.
func (store objectStore) readCommit(name string) (commitObject, error) {
	kind, content, failure := store.read(name)
	if failure != nil {
		return commitObject{}, failure
	}
	if kind != objectCommit {
		return commitObject{}, fmt.Errorf("%s is a %s, and a commit was asked for", name, objectKindWords[kind])
	}
	return parseCommit(name, content)
}

// parseCommit reads a commit's content: its tree on the first line, then its parents, one a line, before any other
// header, as git reads them, the committer's time, then the message after the first blank line. A header of a
// signature continues on lines that start with a space, so no header holds a blank line and the first one ends them.
func parseCommit(name string, content []byte) (commitObject, error) {
	header, message, _ := bytes.Cut(content, []byte("\n\n"))
	lines := strings.Split(string(header), "\n")
	tree, isTree := strings.CutPrefix(lines[0], "tree ")
	if !isTree || !isLowercaseHex(tree, 40) {
		return commitObject{}, fmt.Errorf("the commit %s doesn't start with its tree", name)
	}
	read := commitObject{tree: tree, parents: []string{}, message: string(message)}
	for _, line := range lines[1:] {
		parent, isParent := strings.CutPrefix(line, "parent ")
		if !isParent {
			break
		}
		if !isLowercaseHex(parent, 40) {
			return commitObject{}, fmt.Errorf("the commit %s names a parent that isn't 40 lowercase hex digits", name)
		}
		read.parents = append(read.parents, parent)
	}
	for _, line := range lines[1:] {
		if committer, isCommitter := strings.CutPrefix(line, "committer "); isCommitter {
			read.committed = committedTime(committer)
			break
		}
	}
	return read, nil
}

// committedTime reads the time of a committer line, `Name <email> seconds zone`, from after the last `>`, as git's
// parse_commit_date reads it, so a name or an email holding odd characters doesn't move it. Nil when it doesn't read.
func committedTime(committer string) *int64 {
	email := strings.LastIndexByte(committer, '>')
	if email < 0 {
		return nil
	}
	fields := strings.Fields(committer[email+1:])
	if len(fields) == 0 {
		return nil
	}
	seconds, failure := strconv.ParseInt(fields[0], 10, 64)
	if failure != nil {
		return nil
	}
	return &seconds
}

// gitTreeEntry is one entry of a tree: its mode as git writes it, its name, and the object it names.
type gitTreeEntry struct {
	mode   string
	name   string
	object string
}

// readTree reads the tree named and its entries, an error for an object that isn't a tree.
func (store objectStore) readTree(name string) ([]gitTreeEntry, error) {
	kind, content, failure := store.read(name)
	if failure != nil {
		return nil, failure
	}
	if kind != objectTree {
		return nil, fmt.Errorf("%s is a %s, and a tree was asked for", name, objectKindWords[kind])
	}
	return parseTree(name, content)
}

// parseTree reads a tree's content: each entry its mode in octal digits, a space, its name, a zero byte, then the
// 20 bytes of the object it names. A tree that names one entry twice is refused rather than read as either, since
// which of the two git would answer is no reader's to guess.
func parseTree(name string, content []byte) ([]gitTreeEntry, error) {
	entries := []gitTreeEntry{}
	seen := map[string]bool{}
	for rest := content; len(rest) > 0; {
		mode, afterMode, spaced := bytes.Cut(rest, []byte(" "))
		entryName, afterName, ended := bytes.Cut(afterMode, []byte{0})
		if !spaced || !ended || len(afterName) < 20 || !isOctal(mode) || len(entryName) == 0 || bytes.ContainsRune(entryName, '/') {
			return nil, fmt.Errorf("the tree %s holds an entry that isn't a mode, a name and an object", name)
		}
		if seen[string(entryName)] {
			return nil, fmt.Errorf("the tree %s names %q twice", name, entryName)
		}
		seen[string(entryName)] = true
		entries = append(entries, gitTreeEntry{mode: string(mode), name: string(entryName), object: hex.EncodeToString(afterName[:20])})
		rest = afterName[20:]
	}
	return entries, nil
}

func isOctal(text []byte) bool {
	if len(text) == 0 {
		return false
	}
	for _, character := range text {
		if character < '0' || character > '7' {
			return false
		}
	}
	return true
}

// entryAt reads the entry a tree records at a slash-separated path, reading only the trees along it, and answers
// found false when the tree records nothing there.
func (store objectStore) entryAt(tree string, path string) (entry gitTreeEntry, found bool, failure error) {
	names := strings.Split(path, "/")
	current := gitTreeEntry{mode: treeMode, object: tree}
	for _, name := range names {
		if !isTreeMode(current.mode) {
			return gitTreeEntry{}, false, nil
		}
		entries, failure := store.readTree(current.object)
		if failure != nil {
			return gitTreeEntry{}, false, failure
		}
		next := -1
		for index := range entries {
			if entries[index].name == name {
				next = index
				break
			}
		}
		if next < 0 {
			return gitTreeEntry{}, false, nil
		}
		current = entries[next]
	}
	return current, true, nil
}

// objectStore reads objects from a git directory's store, loose or packed.
type objectStore struct {
	// directory is the objects directory: a linked worktree's is its repository's, which commondir names.
	directory string
	// reads, when set, counts each object read, so a test can hold a walk to what it reads.
	reads *atomic.Int64
}

func newObjectStore(gitDirectory string) objectStore {
	return objectStore{directory: filepath.Join(commonDirectoryOf(gitDirectory), "objects")}
}

// holds says whether the store holds an object, loose or packed, in its own directory or an alternate's, without
// reading it. A name that isn't one is held by no store. Anything but the object's absence that stops the look is an
// error, an alternate that can't be read among them.
func (store objectStore) holds(name string) (bool, error) {
	if !isLowercaseHex(name, 40) {
		return false, nil
	}
	held, failure := store.holdsHere(name)
	if failure != nil || held {
		return held, failure
	}
	alternates, failure := readAlternates(store.directory)
	if failure != nil {
		return false, failure
	}
	for _, alternate := range alternates {
		if held, failure := alternate.holdsHere(name); failure != nil || held {
			return held, failure
		}
	}
	return false, nil
}

// holdsHere says whether the store's own directory holds an object, loose or packed, leaving its alternates unread.
func (store objectStore) holdsHere(name string) (bool, error) {
	_, failure := os.Lstat(filepath.Join(store.directory, name[:2], name[2:]))
	if failure == nil {
		return true, nil
	}
	if !errors.Is(failure, fs.ErrNotExist) {
		return false, fmt.Errorf("the object %s can't be looked for: %w", name, unwrapPath(failure))
	}
	_, failure = store.findPacked(name)
	if errors.Is(failure, errorObjectMissing) {
		return false, nil
	}
	return failure == nil, failure
}

// objectPlace is where an object's entry is read from: by its name, loose or in whichever pack holds it, or at an
// offset in one pack, as an offset delta names its base.
type objectPlace struct {
	name     string
	packPath string
	offset   uint64
}

// storedEntry is one entry as the store keeps it: a whole object, or a delta of the object at base.
type storedEntry struct {
	kind    objectKind
	content []byte
	delta   []byte
	base    objectPlace
}

// read reads an object by its name and holds its content to its name, so a store that answers another object's
// content for a name fails closed. A delta's chain is followed one entry at a time, each file closed before the
// next is opened, then the deltas are applied from the whole object up, so a deep or looping chain holds no file
// open and stops at deltaChainDeepest.
func (store objectStore) read(name string) (objectKind, []byte, error) {
	if !isLowercaseHex(name, 40) {
		return "", nil, fmt.Errorf("%q isn't an object's name, 40 lowercase hex digits", name)
	}
	if store.reads != nil {
		store.reads.Add(1)
	}
	deltas := [][]byte{}
	place := objectPlace{name: name}
	var whole storedEntry
	for {
		if len(deltas) > deltaChainDeepest {
			return "", nil, fmt.Errorf("the object %s can't be read: its chain of deltas is deeper than %d", name, deltaChainDeepest)
		}
		entry, failure := store.readPlace(place)
		if failure != nil {
			if len(deltas) > 0 && place.name != "" {
				failure = fmt.Errorf("the base %s of a delta: %w", place.name, failure)
			}
			return "", nil, fmt.Errorf("the object %s can't be read: %w", name, failure)
		}
		if entry.delta == nil {
			whole = entry
			break
		}
		deltas = append(deltas, entry.delta)
		place = entry.base
	}
	content := whole.content
	for index := len(deltas) - 1; index >= 0; index-- {
		built, failure := applyDelta(content, deltas[index])
		if failure != nil {
			return "", nil, fmt.Errorf("the object %s can't be read: a delta of its chain: %w", name, failure)
		}
		content = built
	}
	if hashed := objectName(whole.kind, content); hashed != name {
		return "", nil, fmt.Errorf("the object %s holds content whose name is %s", name, hashed)
	}
	return whole.kind, content, nil
}

// readPlace reads the one entry at place: a loose object or a pack entry by its name, in the store's own directory
// and then its alternates', or a pack entry by its offset.
func (store objectStore) readPlace(place objectPlace) (storedEntry, error) {
	if place.name == "" {
		return readPackPlace(place)
	}
	entry, failure := store.readNamed(place.name)
	if !errors.Is(failure, errorObjectMissing) {
		return entry, failure
	}
	alternates, failure := readAlternates(store.directory)
	if failure != nil {
		return storedEntry{}, failure
	}
	for _, alternate := range alternates {
		if entry, failure := alternate.readNamed(place.name); !errors.Is(failure, errorObjectMissing) {
			return entry, failure
		}
	}
	return storedEntry{}, errorObjectMissing
}

// readNamed reads the entry named from the store's own directory, loose or packed, leaving its alternates unread, and
// answers errorObjectMissing when neither holds it.
func (store objectStore) readNamed(name string) (storedEntry, error) {
	kind, content, failure := store.readLoose(name)
	if failure == nil {
		return storedEntry{kind: kind, content: content}, nil
	}
	if !errors.Is(failure, fs.ErrNotExist) {
		return storedEntry{}, failure
	}
	place, failure := store.findPacked(name)
	if failure != nil {
		return storedEntry{}, failure
	}
	return readPackPlace(place)
}

// readPackPlace reads the pack entry at place's offset in its pack.
func readPackPlace(place objectPlace) (storedEntry, error) {
	entry, failure := readPackEntry(place.packPath, place.offset)
	if failure != nil {
		return storedEntry{}, fmt.Errorf("the pack %s: %w", filepath.Base(place.packPath), failure)
	}
	return entry, nil
}

// objectName is the name git gives an object: the sha1 of its kind, its size and its content.
func objectName(kind objectKind, content []byte) string {
	hash := sha1.New()
	fmt.Fprintf(hash, "%s %d\x00", objectKindWords[kind], len(content))
	hash.Write(content)
	return hex.EncodeToString(hash.Sum(nil))
}

// readLoose reads a loose object: its kind, its size and its content, after a zero byte, deflated together in a
// file named by its name. A name with no file answers fs.ErrNotExist, so the packs are read next.
func (store objectStore) readLoose(name string) (objectKind, []byte, error) {
	file, failure := os.Open(filepath.Join(store.directory, name[:2], name[2:]))
	if failure != nil {
		// The path is the machine's, and the object's name says which file it was.
		return "", nil, unwrapPath(failure)
	}
	defer file.Close()
	inflated, failure := inflate(file, objectBytesMost+64)
	if failure != nil {
		return "", nil, fmt.Errorf("its loose file: %w", failure)
	}
	header, content, found := bytes.Cut(inflated, []byte{0})
	word, sizeText, spaced := strings.Cut(string(header), " ")
	size, sizeFailure := strconv.Atoi(sizeText)
	kind := kindOfWord(word)
	switch {
	case !found || !spaced || sizeFailure != nil:
		return "", nil, errors.New("its loose file doesn't open with a kind and a size")
	case kind == "":
		return "", nil, fmt.Errorf("its loose file names the kind %q, which no object has", word)
	case size != len(content):
		return "", nil, fmt.Errorf("its loose file says %d bytes and holds %d", size, len(content))
	}
	return kind, content, nil
}

func kindOfWord(word string) objectKind {
	for kind, spelled := range objectKindWords {
		if spelled == word {
			return kind
		}
	}
	return ""
}

// findPacked finds the pack that holds an object, through the pack indexes of the store's own directory, and its
// offset there. A store with no pack directory holds no packs, and one whose pack directory can't be read is an error,
// never an object missing, since what it holds can't be known.
func (store objectStore) findPacked(name string) (objectPlace, error) {
	packDirectory := filepath.Join(store.directory, "pack")
	listed, failure := os.ReadDir(packDirectory)
	if failure != nil && !errors.Is(failure, fs.ErrNotExist) {
		return objectPlace{}, fmt.Errorf("the pack directory can't be read: %w", unwrapPath(failure))
	}
	raw, _ := hex.DecodeString(name)
	for _, listedEntry := range listed {
		if !strings.HasPrefix(listedEntry.Name(), "pack-") || !strings.HasSuffix(listedEntry.Name(), ".idx") {
			continue
		}
		indexPath := filepath.Join(packDirectory, listedEntry.Name())
		offset, found, failure := findInPackIndex(indexPath, raw)
		if failure != nil {
			return objectPlace{}, fmt.Errorf("the pack index %s: %w", filepath.Base(indexPath), failure)
		}
		if found {
			return objectPlace{packPath: strings.TrimSuffix(indexPath, ".idx") + ".pack", offset: offset}, nil
		}
	}
	return objectPlace{}, errorObjectMissing
}

// findInPackIndex finds an object's offset in its pack through a version 2 pack index: a fan-out table of how many
// names start at or below each first byte, the names sorted, their checksums, then each offset in four bytes, or,
// with the top bit set, the place of its eight bytes in a table of large offsets. It reads only the bytes it needs.
func findInPackIndex(indexPath string, name []byte) (uint64, bool, error) {
	file, failure := os.Open(indexPath)
	if failure != nil {
		return 0, false, unwrapPath(failure)
	}
	defer file.Close()
	header := make([]byte, packIndexHeaderBytes)
	if _, failure := file.ReadAt(header, 0); failure != nil {
		return 0, false, fmt.Errorf("its header can't be read: %w", failure)
	}
	if !bytes.Equal(header[:4], packIndexMagic) || binary.BigEndian.Uint32(header[4:8]) != 2 {
		return 0, false, errors.New("it isn't a pack index of version 2")
	}
	fanOut := func(index int) int64 { return int64(binary.BigEndian.Uint32(header[8+index*4:])) }
	count := fanOut(255)
	low, high := int64(0), fanOut(int(name[0]))
	if name[0] > 0 {
		low = fanOut(int(name[0]) - 1)
	}
	if low > high || high > count {
		return 0, false, errors.New("its fan-out table doesn't count up")
	}
	entry := make([]byte, 20)
	for low < high {
		middle := low + (high-low)/2
		if _, failure := file.ReadAt(entry, packIndexHeaderBytes+middle*20); failure != nil {
			return 0, false, fmt.Errorf("a name can't be read: %w", failure)
		}
		switch comparison := bytes.Compare(entry, name); {
		case comparison == 0:
			return readPackOffset(file, count, middle)
		case comparison < 0:
			low = middle + 1
		default:
			high = middle
		}
	}
	return 0, false, nil
}

// readPackOffset reads the offset of the index's entry at position, among count entries.
func readPackOffset(file *os.File, count int64, position int64) (uint64, bool, error) {
	small := make([]byte, 4)
	// After the header come count names of 20 bytes and count checksums of 4, then the offsets.
	if _, failure := file.ReadAt(small, packIndexHeaderBytes+count*24+position*4); failure != nil {
		return 0, false, fmt.Errorf("an offset can't be read: %w", failure)
	}
	offset := binary.BigEndian.Uint32(small)
	if offset&0x80000000 == 0 {
		return uint64(offset), true, nil
	}
	large := make([]byte, 8)
	if _, failure := file.ReadAt(large, packIndexHeaderBytes+count*28+int64(offset&0x7fffffff)*8); failure != nil {
		return 0, false, fmt.Errorf("a large offset can't be read: %w", failure)
	}
	return binary.BigEndian.Uint64(large), true, nil
}

// readPackEntry reads the entry at offset in a pack of version 2 or 3: its type and size, then its content
// deflated, or for a delta where its base is and the delta deflated.
func readPackEntry(packPath string, offset uint64) (storedEntry, error) {
	file, failure := os.Open(packPath)
	if failure != nil {
		return storedEntry{}, unwrapPath(failure)
	}
	defer file.Close()
	information, failure := file.Stat()
	if failure != nil {
		return storedEntry{}, unwrapPath(failure)
	}
	header := make([]byte, 12)
	if _, failure := file.ReadAt(header, 0); failure != nil {
		return storedEntry{}, fmt.Errorf("its header can't be read: %w", failure)
	}
	if version := binary.BigEndian.Uint32(header[4:8]); string(header[:4]) != "PACK" || (version != 2 && version != 3) {
		return storedEntry{}, errors.New("it isn't a pack of version 2 or 3")
	}
	if offset < 12 || offset >= uint64(information.Size()) {
		return storedEntry{}, fmt.Errorf("the offset %d is outside its entries", offset)
	}
	reader := bufio.NewReader(io.NewSectionReader(file, int64(offset), information.Size()-int64(offset)))
	first, failure := reader.ReadByte()
	if failure != nil {
		return storedEntry{}, fmt.Errorf("the entry at %d can't be read: %w", offset, failure)
	}
	typeNumber := (first >> 4) & 7
	size := uint64(first & 0x0f)
	for shift := 4; first&0x80 != 0; shift += 7 {
		if shift > 57 {
			return storedEntry{}, fmt.Errorf("the entry at %d says a size too long to hold", offset)
		}
		if first, failure = reader.ReadByte(); failure != nil {
			return storedEntry{}, fmt.Errorf("the entry at %d is cut off: %w", offset, failure)
		}
		size |= uint64(first&0x7f) << shift
	}
	if size > objectBytesMost {
		return storedEntry{}, fmt.Errorf("the entry at %d says %d bytes, past the %d an object may take", offset, size, objectBytesMost)
	}
	entry := storedEntry{}
	switch typeNumber {
	case packedOffsetDelta:
		distance, failure := readOffsetDistance(reader)
		if failure != nil {
			return storedEntry{}, fmt.Errorf("the delta at %d: %w", offset, failure)
		}
		// A distance of zero would name the delta itself, and one past the start names no entry.
		if distance == 0 || distance > offset {
			return storedEntry{}, fmt.Errorf("the delta at %d names its base %d bytes back, which is no earlier entry", offset, distance)
		}
		entry.base = objectPlace{packPath: packPath, offset: offset - distance}
	case packedReferenceDelta:
		baseName := make([]byte, 20)
		if _, failure := io.ReadFull(reader, baseName); failure != nil {
			return storedEntry{}, fmt.Errorf("the delta at %d is cut off before its base's name: %w", offset, failure)
		}
		entry.base = objectPlace{name: hex.EncodeToString(baseName)}
	default:
		kind, whole := packedKinds[typeNumber]
		if !whole {
			return storedEntry{}, fmt.Errorf("the entry at %d has the type %d, which no entry has", offset, typeNumber)
		}
		entry.kind = kind
	}
	content, failure := inflateExactly(reader, size)
	if failure != nil {
		return storedEntry{}, fmt.Errorf("the entry at %d: %w", offset, failure)
	}
	if entry.kind == "" {
		entry.delta = content
	} else {
		entry.content = content
	}
	return entry, nil
}

// readOffsetDistance reads how far back an offset delta's base starts: seven bits a byte, most significant first,
// each byte after the first adding one before it shifts, so no distance has two spellings.
func readOffsetDistance(reader *bufio.Reader) (uint64, error) {
	next, failure := reader.ReadByte()
	if failure != nil {
		return 0, fmt.Errorf("its base's distance is cut off: %w", failure)
	}
	distance := uint64(next & 0x7f)
	for next&0x80 != 0 {
		if distance >= 1<<56 {
			return 0, errors.New("its base's distance is too long to hold")
		}
		if next, failure = reader.ReadByte(); failure != nil {
			return 0, fmt.Errorf("its base's distance is cut off: %w", failure)
		}
		distance = ((distance + 1) << 7) | uint64(next&0x7f)
	}
	return distance, nil
}

// inflate reads a zlib stream whole, at most most bytes of it, to its end, where zlib checks its checksum.
func inflate(reader io.Reader, most int) ([]byte, error) {
	inflater, failure := zlib.NewReader(reader)
	if failure != nil {
		return nil, fmt.Errorf("it isn't deflated: %w", failure)
	}
	defer inflater.Close()
	content, failure := io.ReadAll(io.LimitReader(inflater, int64(most)+1))
	if failure != nil {
		return nil, fmt.Errorf("it doesn't inflate: %w", failure)
	}
	if len(content) > most {
		return nil, fmt.Errorf("it inflates past the %d bytes it may take", most)
	}
	return content, nil
}

// inflateExactly inflates what a pack entry says is size bytes, and holds it to that size.
func inflateExactly(reader io.Reader, size uint64) ([]byte, error) {
	content, failure := inflate(reader, int(size))
	if failure != nil {
		return nil, failure
	}
	if uint64(len(content)) != size {
		return nil, fmt.Errorf("it says %d bytes and inflates to %d", size, len(content))
	}
	return content, nil
}

// applyDelta builds an object from its base and a delta: the base's size and the result's, then instructions that
// either copy a run of the base or insert bytes the delta holds.
func applyDelta(base []byte, delta []byte) ([]byte, error) {
	position := 0
	readSize := func() (uint64, error) {
		size := uint64(0)
		for shift := 0; ; shift += 7 {
			if position >= len(delta) || shift > 57 {
				return 0, errors.New("its sizes are cut off")
			}
			next := delta[position]
			position++
			size |= uint64(next&0x7f) << shift
			if next&0x80 == 0 {
				return size, nil
			}
		}
	}
	baseSize, failure := readSize()
	if failure != nil {
		return nil, failure
	}
	resultSize, failure := readSize()
	if failure != nil {
		return nil, failure
	}
	if baseSize != uint64(len(base)) {
		return nil, fmt.Errorf("it is of a base of %d bytes, and its base holds %d", baseSize, len(base))
	}
	if resultSize > objectBytesMost {
		return nil, fmt.Errorf("it builds %d bytes, past the %d an object may take", resultSize, objectBytesMost)
	}
	result := make([]byte, 0, resultSize)
	for position < len(delta) {
		instruction := delta[position]
		position++
		switch {
		case instruction&0x80 != 0:
			// The low four bits say which bytes of the copy's offset follow, the next three which of its size.
			copyOffset, copySize := uint64(0), uint64(0)
			for bit := range 7 {
				if instruction&(1<<bit) == 0 {
					continue
				}
				if position >= len(delta) {
					return nil, errors.New("a copy is cut off")
				}
				if bit < 4 {
					copyOffset |= uint64(delta[position]) << (8 * bit)
				} else {
					copySize |= uint64(delta[position]) << (8 * (bit - 4))
				}
				position++
			}
			if copySize == 0 {
				copySize = 0x10000
			}
			if copyOffset+copySize > uint64(len(base)) {
				return nil, errors.New("a copy reaches past its base")
			}
			if uint64(len(result))+copySize > resultSize {
				return nil, errors.New("a copy builds past the size it says")
			}
			result = append(result, base[copyOffset:copyOffset+copySize]...)
		case instruction != 0:
			inserted := int(instruction)
			if position+inserted > len(delta) {
				return nil, errors.New("an insert is cut off")
			}
			if uint64(len(result)+inserted) > resultSize {
				return nil, errors.New("an insert builds past the size it says")
			}
			result = append(result, delta[position:position+inserted]...)
			position += inserted
		default:
			return nil, errors.New("it holds the instruction zero, which git reserves")
		}
	}
	if uint64(len(result)) != resultSize {
		return nil, fmt.Errorf("it says %d bytes and builds %d", resultSize, len(result))
	}
	return result, nil
}
