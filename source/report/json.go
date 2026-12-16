package report

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// The standard library's decoder replaces invalid UTF-8 and lone surrogates and lets a duplicate key
// win silently, and the contract reads each of those as NotJson. It also forgets the order of an object's
// keys, which the contract needs to name the first unknown field. So the reader parses with its own
// strict parser, into this tree.

type jsonKind int

const (
	jsonNull jsonKind = iota
	jsonBoolean
	jsonNumber
	jsonString
	jsonArray
	jsonObject
)

// jsonValue is one parsed JSON value. A number keeps its literal text, so a count can tell 3 from 3.0.
type jsonValue struct {
	kind    jsonKind
	boolean bool
	// text is a string's decoded value or a number's literal.
	text    string
	items   []*jsonValue
	members []jsonMember
	// memberIndexes finds a member by key, and while parsing it catches a duplicate key.
	memberIndexes map[string]int
	// pendingKey holds an object's key between its colon and its value, while parsing.
	pendingKey string
	// start and end are the value's span in the parsed text, so a Baseline keeps its value as received.
	start int
	end   int
}

type jsonMember struct {
	key   string
	value *jsonValue
}

// member is the value under key, or nil when the object has none.
func (value *jsonValue) member(key string) *jsonValue {
	index, found := value.memberIndexes[key]
	if !found {
		return nil
	}
	return value.members[index].value
}

// float is a number's value as a 64-bit float: infinite when the literal is past what one holds.
func (value *jsonValue) float() float64 {
	// The literal already matched JSON's grammar, so the only error left is range, and then ParseFloat
	// returns the infinity the contract refuses.
	number, _ := strconv.ParseFloat(value.text, 64)
	return number
}

// isFinite says whether a number's value is held finite by a 64-bit float.
func (value *jsonValue) isFinite() bool {
	number := value.float()
	return !math.IsInf(number, 0) && !math.IsNaN(number)
}

// isIntegerLiteral says whether a number is written with no fraction and no exponent, as a count is.
func (value *jsonValue) isIntegerLiteral() bool {
	return !strings.ContainsAny(value.text, ".eE")
}

type jsonParser struct {
	text     []byte
	position int
}

// ValidJSON says whether text is exactly one JSON value as the report reads JSON: valid UTF-8, no lone
// surrogate, no duplicate key, nothing but whitespace around it. A steward reads STEWARD_PREVIOUS_BASELINE with it,
// since what a Baseline held is handed back and is held to the grammar it was written in.
func ValidJSON(text []byte) bool {
	_, parsed := parseJSON(text)
	return parsed
}

// parseJSONObject parses text as exactly one JSON object, strictly, as parseJSON does. It answers false for
// anything else.
func parseJSONObject(text []byte) (*jsonValue, bool) {
	root, parsed := parseJSON(text)
	if !parsed || root.kind != jsonObject {
		return nil, false
	}
	return root, true
}

// parseJSON parses text as exactly one JSON value, strictly: valid UTF-8, no lone surrogate, no duplicate
// key, nothing but whitespace around it. It answers false for anything else.
func parseJSON(text []byte) (*jsonValue, bool) {
	if !utf8.Valid(text) {
		return nil, false
	}
	parser := jsonParser{text: text}
	root, parsed := parser.parse()
	if !parsed {
		return nil, false
	}
	parser.skipSpace()
	if parser.position != len(text) {
		return nil, false
	}
	return root, true
}

func (parser *jsonParser) skipSpace() {
	for parser.position < len(parser.text) {
		switch parser.text[parser.position] {
		case ' ', '\t', '\n', '\r':
			parser.position++
		default:
			return
		}
	}
}

// parse reads one value with an explicit stack of open containers rather than recursion, since a report
// arrives from code under judgment and its nesting has no bound but its length.
func (parser *jsonParser) parse() (*jsonValue, bool) {
	var stack []*jsonValue
	for {
		parser.skipSpace()
		if parser.position >= len(parser.text) {
			return nil, false
		}
		start := parser.position
		var completed *jsonValue
		switch character := parser.text[parser.position]; {
		case character == '{':
			parser.position++
			container := &jsonValue{kind: jsonObject, start: start, memberIndexes: map[string]int{}}
			parser.skipSpace()
			if parser.position < len(parser.text) && parser.text[parser.position] == '}' {
				parser.position++
				container.end = parser.position
				completed = container
				break
			}
			if !parser.readKey(container) {
				return nil, false
			}
			stack = append(stack, container)
			continue
		case character == '[':
			parser.position++
			container := &jsonValue{kind: jsonArray, start: start}
			parser.skipSpace()
			if parser.position < len(parser.text) && parser.text[parser.position] == ']' {
				parser.position++
				container.end = parser.position
				completed = container
				break
			}
			stack = append(stack, container)
			continue
		case character == '"':
			text, read := parser.readString()
			if !read {
				return nil, false
			}
			completed = &jsonValue{kind: jsonString, text: text}
		case character == '-' || (character >= '0' && character <= '9'):
			if !parser.readNumber() {
				return nil, false
			}
			completed = &jsonValue{kind: jsonNumber, text: string(parser.text[start:parser.position])}
		case character == 't':
			if !parser.readLiteral("true") {
				return nil, false
			}
			completed = &jsonValue{kind: jsonBoolean, boolean: true}
		case character == 'f':
			if !parser.readLiteral("false") {
				return nil, false
			}
			completed = &jsonValue{kind: jsonBoolean}
		case character == 'n':
			if !parser.readLiteral("null") {
				return nil, false
			}
			completed = &jsonValue{kind: jsonNull}
		default:
			return nil, false
		}
		if completed.end == 0 {
			completed.start = start
			completed.end = parser.position
		}

		// Attach the completed value to its container, and close every container that ends here.
		for {
			if len(stack) == 0 {
				return completed, true
			}
			parent := stack[len(stack)-1]
			if parent.kind == jsonObject {
				parent.memberIndexes[parent.pendingKey] = len(parent.members)
				parent.members = append(parent.members, jsonMember{key: parent.pendingKey, value: completed})
			} else {
				parent.items = append(parent.items, completed)
			}
			parser.skipSpace()
			if parser.position >= len(parser.text) {
				return nil, false
			}
			if parser.text[parser.position] == ',' {
				parser.position++
				if parent.kind == jsonObject && !parser.readKey(parent) {
					return nil, false
				}
				break
			}
			closing := byte(']')
			if parent.kind == jsonObject {
				closing = '}'
			}
			if parser.text[parser.position] != closing {
				return nil, false
			}
			parser.position++
			parent.end = parser.position
			stack = stack[:len(stack)-1]
			completed = parent
		}
	}
}

// readKey reads an object's key and its colon, refusing a key the object already holds.
func (parser *jsonParser) readKey(container *jsonValue) bool {
	parser.skipSpace()
	if parser.position >= len(parser.text) || parser.text[parser.position] != '"' {
		return false
	}
	key, read := parser.readString()
	if !read {
		return false
	}
	if _, duplicate := container.memberIndexes[key]; duplicate {
		return false
	}
	parser.skipSpace()
	if parser.position >= len(parser.text) || parser.text[parser.position] != ':' {
		return false
	}
	parser.position++
	container.pendingKey = key
	return true
}

func (parser *jsonParser) readLiteral(literal string) bool {
	if !strings.HasPrefix(string(parser.text[parser.position:min(len(parser.text), parser.position+len(literal))]), literal) {
		return false
	}
	parser.position += len(literal)
	return true
}

// readNumber reads JSON's number grammar: -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?
func (parser *jsonParser) readNumber() bool {
	if parser.peek('-') {
		parser.position++
	}
	if parser.peek('0') {
		parser.position++
	} else if !parser.readDigits() {
		return false
	}
	if parser.peek('.') {
		parser.position++
		if !parser.readDigits() {
			return false
		}
	}
	if parser.peek('e') || parser.peek('E') {
		parser.position++
		if parser.peek('+') || parser.peek('-') {
			parser.position++
		}
		if !parser.readDigits() {
			return false
		}
	}
	return true
}

func (parser *jsonParser) readDigits() bool {
	start := parser.position
	for parser.position < len(parser.text) && parser.text[parser.position] >= '0' && parser.text[parser.position] <= '9' {
		parser.position++
	}
	return parser.position > start
}

func (parser *jsonParser) peek(character byte) bool {
	return parser.position < len(parser.text) && parser.text[parser.position] == character
}

// readString reads a string from its opening quote, decoding escapes and refusing a raw control
// character or a surrogate that isn't half of a pair.
func (parser *jsonParser) readString() (string, bool) {
	parser.position++
	start := parser.position
	var builder strings.Builder
	escaped := false
	for parser.position < len(parser.text) {
		character := parser.text[parser.position]
		switch {
		case character == '"':
			parser.position++
			if !escaped {
				return string(parser.text[start : parser.position-1]), true
			}
			return builder.String(), true
		case character < 0x20:
			return "", false
		case character == '\\':
			if !escaped {
				escaped = true
				builder.Write(parser.text[start:parser.position])
			}
			parser.position++
			if parser.position >= len(parser.text) {
				return "", false
			}
			switch parser.text[parser.position] {
			case '"':
				builder.WriteByte('"')
			case '\\':
				builder.WriteByte('\\')
			case '/':
				builder.WriteByte('/')
			case 'b':
				builder.WriteByte('\b')
			case 'f':
				builder.WriteByte('\f')
			case 'n':
				builder.WriteByte('\n')
			case 'r':
				builder.WriteByte('\r')
			case 't':
				builder.WriteByte('\t')
			case 'u':
				codePoint, read := parser.readHexadecimalUnit()
				if !read {
					return "", false
				}
				switch {
				case utf16.IsSurrogate(rune(codePoint)) && codePoint < 0xDC00:
					// A high surrogate stands only as the first half of a pair.
					if !(parser.peekAt(1, '\\') && parser.peekAt(2, 'u')) {
						return "", false
					}
					parser.position += 2
					low, lowRead := parser.readHexadecimalUnit()
					if !lowRead || low < 0xDC00 || low > 0xDFFF {
						return "", false
					}
					builder.WriteRune(utf16.DecodeRune(rune(codePoint), rune(low)))
				case utf16.IsSurrogate(rune(codePoint)):
					return "", false
				default:
					builder.WriteRune(rune(codePoint))
				}
			default:
				return "", false
			}
			parser.position++
		default:
			// The whole text is already valid UTF-8, so a byte here is part of a character, copied as it is.
			if escaped {
				builder.WriteByte(character)
			}
			parser.position++
		}
	}
	return "", false
}

func (parser *jsonParser) peekAt(offset int, character byte) bool {
	return parser.position+offset < len(parser.text) && parser.text[parser.position+offset] == character
}

// readHexadecimalUnit reads the four hex digits after `\u`, leaving the position on the last of them.
func (parser *jsonParser) readHexadecimalUnit() (int, bool) {
	if parser.position+4 >= len(parser.text) {
		return 0, false
	}
	unit, failure := strconv.ParseUint(string(parser.text[parser.position+1:parser.position+5]), 16, 32)
	if failure != nil {
		return 0, false
	}
	parser.position += 4
	return int(unit), true
}
