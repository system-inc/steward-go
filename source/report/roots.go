package report

import "strings"

// RelativeToRoots takes each root, an absolute path such as the project's root, out of text: a path under a root is
// written relative to it, and the root itself as `.`, so text a steward builds holds no path on its machine
// (libraries/nexus/source/steward/contract/Report.md, Text). A root is taken out only where it stands as a whole path,
// so a sibling that starts with the same letters, such as /work/project-old beside /work/project, and a longer path
// that ends with them are left as they are. An empty root, and `/` alone, are no root and take nothing out.
func RelativeToRoots(text string, roots ...string) string {
	for _, root := range roots {
		text = relativeToRoot(text, strings.TrimRight(root, `/\`))
	}
	return text
}

func relativeToRoot(text string, root string) string {
	if root == "" || !strings.Contains(text, root) {
		return text
	}
	var builder strings.Builder
	for {
		index := strings.Index(text, root)
		if index < 0 {
			break
		}
		after := text[index+len(root):]
		// A root preceded by a name's character or a separator is the end of a longer path, and one followed
		// by a name's character is the start of a sibling, so neither is this root.
		if (index > 0 && (continuesName(text[index-1]) || isSeparator(text[index-1]))) || (after != "" && continuesNameAt(after)) {
			builder.WriteString(text[:index+len(root)])
			text = after
			continue
		}
		builder.WriteString(text[:index])
		if after != "" && isSeparator(after[0]) {
			after = after[1:]
		} else {
			builder.WriteByte('.')
		}
		text = after
	}
	builder.WriteString(text)
	return builder.String()
}

func isSeparator(character byte) bool {
	return character == '/' || character == '\\'
}

// continuesName says whether a byte can be part of a file's name: a letter, a digit, one of the marks names
// commonly hold, or a byte of a character past ASCII, which is read as a name's to keep a path whole.
func continuesName(character byte) bool {
	switch {
	case character >= 'a' && character <= 'z', character >= 'A' && character <= 'Z', character >= '0' && character <= '9':
		return true
	case character >= 0x80:
		return true
	}
	return strings.IndexByte("_-+~@", character) >= 0
}

// continuesNameAt says whether text, which follows a root, carries the root's last name on: a name's
// character, or a dot followed by one, as in project.old. A dot that ends a sentence leaves the root whole.
func continuesNameAt(text string) bool {
	if continuesName(text[0]) {
		return true
	}
	return text[0] == '.' && len(text) > 1 && continuesName(text[1])
}
