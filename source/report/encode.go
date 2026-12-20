package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The writer encodes each object itself rather than through encoding/json, so the fields come out in
// their table's order and every text is held to its bound on the way, shortened and saying so.

// encoder gathers the first field that can't be written at all, such as a number no JSON holds, and takes the
// roots it is handed out of every free text it writes.
type encoder struct {
	failed *finding
	roots  []string
}

// free readies free text for its field: each root taken out first, so a path is never cut in the middle, then
// held to its bound.
func (encoder *encoder) free(value string, bound int) string {
	return shorten(RelativeToRoots(value, encoder.roots...), bound)
}

func (encoder *encoder) fail(failed *finding) {
	if encoder.failed == nil {
		encoder.failed = failed
	}
}

type objectBuilder struct {
	encoder *encoder
	buffer  []byte
	path    string
	members int
}

func (encoder *encoder) object(path string) *objectBuilder {
	return &objectBuilder{encoder: encoder, buffer: []byte{'{'}, path: path}
}

func (builder *objectBuilder) close() []byte {
	return append(builder.buffer, '}')
}

func (builder *objectBuilder) key(name string) {
	if builder.members > 0 {
		builder.buffer = append(builder.buffer, ',')
	}
	builder.members++
	builder.buffer = appendString(builder.buffer, name)
	builder.buffer = append(builder.buffer, ':')
}

// text writes free text, with the roots taken out and shortened to its bound.
func (builder *objectBuilder) text(name string, value string, bound int) {
	builder.key(name)
	builder.buffer = appendString(builder.buffer, builder.encoder.free(value, bound))
}

func (builder *objectBuilder) optionalText(name string, value *string, bound int) {
	if value != nil {
		builder.text(name, *value, bound)
	}
}

// optionalLine writes free text as one line: the roots taken out, each run of characters a line may not hold
// made one space and a run at either end dropped, then shortened to the text's bound.
func (builder *objectBuilder) optionalLine(name string, value *string) {
	if value != nil {
		builder.key(name)
		builder.buffer = appendString(builder.buffer, shorten(OneLine(RelativeToRoots(*value, builder.encoder.roots...)), TextBound))
	}
}

// exact writes text held to a grammar or a closed set, such as a path or a phase, as it was given. Cutting
// it would make it name something else, so the reader's check refuses it instead when it doesn't fit.
func (builder *objectBuilder) exact(name string, value string) {
	builder.key(name)
	builder.buffer = appendString(builder.buffer, value)
}

func (builder *objectBuilder) optionalExact(name string, value *string) {
	if value != nil {
		builder.exact(name, *value)
	}
}

func (builder *objectBuilder) count(name string, value uint64) {
	builder.key(name)
	builder.buffer = strconv.AppendUint(builder.buffer, value, 10)
}

func (builder *objectBuilder) optionalCount(name string, value *uint64) {
	if value != nil {
		builder.count(name, *value)
	}
}

// trueOnly writes a field held to `true` alone when value is true, and nothing when it is false, since false is
// outside such a field's set.
func (builder *objectBuilder) trueOnly(name string, value bool) {
	if value {
		builder.key(name)
		builder.buffer = append(builder.buffer, "true"...)
	}
}

func (builder *objectBuilder) number(name string, value float64) {
	builder.key(name)
	builder.buffer = builder.appendNumber(builder.buffer, value, joinPath(builder.path, name))
}

func (builder *objectBuilder) optionalNumber(name string, value *float64) {
	if value != nil {
		builder.number(name, *value)
	}
}

// appendNumber writes a finite number as encoding/json does, and records a number JSON can't hold as
// outside its field's set, the reason a reader gives for one past what a 64-bit float holds.
func (builder *objectBuilder) appendNumber(buffer []byte, value float64, path string) []byte {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		builder.encoder.fail(fieldFinding(ReasonValueNotInSet, path))
		return append(buffer, '0')
	}
	// Marshaling a finite float64 can't fail.
	encoded, _ := json.Marshal(value)
	return append(buffer, encoded...)
}

func (builder *objectBuilder) nested(name string, child *objectBuilder) {
	builder.key(name)
	builder.buffer = append(builder.buffer, child.close()...)
}

func (builder *objectBuilder) child(name string) *objectBuilder {
	return builder.encoder.object(joinPath(builder.path, name))
}

// objects writes an array of objects, each built by item at its own path.
func (builder *objectBuilder) objects(name string, length int, item func(index int, child *objectBuilder)) {
	builder.key(name)
	builder.buffer = append(builder.buffer, '[')
	for index := range length {
		if index > 0 {
			builder.buffer = append(builder.buffer, ',')
		}
		child := builder.encoder.object(joinPath(joinPath(builder.path, name), strconv.Itoa(index)))
		item(index, child)
		builder.buffer = append(builder.buffer, child.close()...)
	}
	builder.buffer = append(builder.buffer, ']')
}

// toolLines writes a tool's own last lines held to a Failure's bounds, when there are any to write. The roots come
// out of each line before the lines are cut, so a cut never leaves half a root.
func (builder *objectBuilder) toolLines(name string, lines []string) {
	if lines == nil {
		return
	}
	relative := make([]string, len(lines))
	for index, line := range lines {
		relative[index] = RelativeToRoots(line, builder.encoder.roots...)
	}
	builder.texts(name, FailureLines(relative), TextBound)
}

func (builder *objectBuilder) texts(name string, values []string, bound int) {
	builder.key(name)
	builder.buffer = append(builder.buffer, '[')
	for index, value := range values {
		if index > 0 {
			builder.buffer = append(builder.buffer, ',')
		}
		builder.buffer = appendString(builder.buffer, builder.encoder.free(value, bound))
	}
	builder.buffer = append(builder.buffer, ']')
}

// exactTexts writes an array of text held to a grammar, each as it was given, as exact writes one.
func (builder *objectBuilder) exactTexts(name string, values []string) {
	builder.key(name)
	builder.buffer = append(builder.buffer, '[')
	for index, value := range values {
		if index > 0 {
			builder.buffer = append(builder.buffer, ',')
		}
		builder.buffer = appendString(builder.buffer, value)
	}
	builder.buffer = append(builder.buffer, ']')
}

// textMap writes an object of text to text, keys in sorted order so the same map is always the same text.
func (builder *objectBuilder) textMap(name string, values map[string]string) {
	child := builder.child(name)
	for _, key := range slices.Sorted(maps.Keys(values)) {
		child.text(builder.encoder.free(key, TextBound), values[key], TextBound)
	}
	builder.nested(name, child)
}

// shorten holds a text to bound characters, Unicode code points. A longer text keeps its start and ends
// saying it was cut and from how long, within the bound.
func shorten(value string, bound int) string {
	value = strings.ToValidUTF8(value, "�")
	length := utf8.RuneCountInString(value)
	if length <= bound {
		return value
	}
	marker := fmt.Sprintf(" [cut from %d characters]", length)
	keep := bound - utf8.RuneCountInString(marker)
	cut := 0
	for range keep {
		_, size := utf8.DecodeRuneInString(value[cut:])
		cut += size
	}
	return value[:cut] + marker
}

// OneLine is text as libraries/nexus/source/steward/contract/Report.md's line holds it, as the writer makes it: each
// run of control characters, format characters and line or paragraph separators made one space, and a run at either end
// dropped.
func OneLine(text string) string {
	var builder strings.Builder
	pendingSpace := false
	for _, character := range text {
		if breaksLine(character) {
			pendingSpace = builder.Len() > 0
			continue
		}
		if pendingSpace {
			builder.WriteByte(' ')
			pendingSpace = false
		}
		builder.WriteRune(character)
	}
	return builder.String()
}

// FailureLines holds a tool's lines to a Failure's bounds, as the writer does: its last lines, since they say
// most about a failure, at most 30, each at most 400 characters. Past 30, the first line kept says how many
// came before and from how many, and a longer line keeps its start and says it was cut.
func FailureLines(lines []string) []string {
	if len(lines) > linesBound {
		kept := lines[len(lines)-(linesBound-1):]
		marker := fmt.Sprintf("[the first %d lines cut, from %d]", len(lines)-len(kept), len(lines))
		lines = append([]string{marker}, kept...)
	}
	bounded := make([]string, len(lines))
	for index, line := range lines {
		bounded[index] = shorten(line, TextBound)
	}
	return bounded
}

// appendString writes a JSON string. Characters past ASCII are written as UTF-8, and the control
// characters JSON forbids raw are escaped, so the text never holds a newline that would split a line.
func appendString(buffer []byte, value string) []byte {
	value = strings.ToValidUTF8(value, "�")
	buffer = append(buffer, '"')
	for index := range len(value) {
		character := value[index]
		switch {
		case character == '"':
			buffer = append(buffer, '\\', '"')
		case character == '\\':
			buffer = append(buffer, '\\', '\\')
		case character == '\n':
			buffer = append(buffer, '\\', 'n')
		case character == '\r':
			buffer = append(buffer, '\\', 'r')
		case character == '\t':
			buffer = append(buffer, '\\', 't')
		case character < 0x20:
			buffer = fmt.Appendf(buffer, `\u%04x`, character)
		default:
			buffer = append(buffer, character)
		}
	}
	return append(buffer, '"')
}

// encodeObject writes one object's JSON text, its type first and then its fields in its table's order, with
// each of roots taken out of every free text.
func encodeObject(object Object, roots []string) ([]byte, *finding) {
	encoder := &encoder{roots: roots}
	builder := encoder.object("")
	builder.exact("type", string(object.Type()))
	switch value := object.(type) {
	case Begin:
		builder.exact("format", stewardReportFormat)
		builder.count("version", stewardReportVersion)
		builder.exact("command", string(value.Command))
		builder.text("project", value.Project, TextBound)
		builder.optionalExact("commit", value.Commit)
		builder.optionalExact("base", value.Base)
		if value.Steps != nil {
			// Each name is written as a StepStarted writes it, so a step asked reads the same as the step that ran.
			builder.texts("steps", value.Steps, TextBound)
		}
		if value.RunReason != nil {
			builder.exact("runReason", string(*value.RunReason))
		}
		builder.trueOnly("replayOnly", value.ReplayOnly)
	case Machine:
		builder.optionalText("model", value.Model, TextBound)
		builder.optionalText("chip", value.Chip, TextBound)
		builder.optionalCount("cores", value.Cores)
		builder.optionalCount("memoryBytes", value.MemoryBytes)
		builder.optionalText("os", value.OperatingSystem, TextBound)
		builder.optionalText("osVersion", value.OperatingSystemVersion, TextBound)
		builder.optionalNumber("load", value.Load)
		if value.Toolchains != nil {
			builder.textMap("toolchains", value.Toolchains)
		}
	case StepStarted:
		builder.text("name", value.Name, TextBound)
		builder.exact("phase", string(value.Phase))
	case StepEnded:
		builder.text("name", value.Name, TextBound)
		builder.exact("phase", string(value.Phase))
		builder.exact("outcome", string(value.Outcome))
		builder.number("seconds", value.Seconds)
		if value.Parts != nil {
			builder.objects("parts", len(value.Parts), func(index int, child *objectBuilder) {
				child.text("name", value.Parts[index].Name, TextBound)
				child.number("seconds", value.Parts[index].Seconds)
				child.trueOnly("beside", value.Parts[index].Beside)
			})
		}
		builder.optionalLine("reason", value.Reason)
		builder.optionalLine("scope", value.Scope)
		if value.ReplayedFrom != nil {
			replayedFrom := builder.child("replayedFrom")
			replayedFrom.exact("commit", value.ReplayedFrom.Commit)
			replayedFrom.exact("runReason", string(value.ReplayedFrom.RunReason))
			replayedFrom.count("recordedAtInMilliseconds", value.ReplayedFrom.RecordedAtInMilliseconds)
			builder.nested("replayedFrom", replayedFrom)
		}
	case UnitEnded:
		builder.text("step", value.Step, TextBound)
		builder.text("name", value.Name, TextBound)
		builder.exact("outcome", string(value.Outcome))
		builder.number("seconds", value.Seconds)
		builder.optionalText("why", value.Why, whyBound)
		// Written as a StepEnded's reason is, so a skipped unit's reason reads as a skipped step's.
		builder.optionalLine("reason", value.Reason)
		if value.Shard != nil {
			shard := builder.child("shard")
			shard.count("index", value.Shard.Index)
			shard.count("of", value.Shard.Of)
			builder.nested("shard", shard)
		}
		if value.Slowest != nil {
			slowest := builder.child("slowest")
			slowest.text("name", value.Slowest.Name, TextBound)
			slowest.number("seconds", value.Slowest.Seconds)
			builder.nested("slowest", slowest)
		}
	case Count:
		builder.text("name", value.Name, TextBound)
		builder.count("value", value.Value)
		builder.optionalText("step", value.Step, TextBound)
	case Metric:
		builder.text("name", value.Name, TextBound)
		builder.optionalNumber("value", value.Value)
		builder.text("unit", value.Unit, TextBound)
		builder.exact("better", string(value.Better))
		builder.exact("measured", string(value.Measured))
	case Finding:
		builder.text("step", value.Step, TextBound)
		builder.optionalExact("file", value.File)
		builder.optionalCount("line", value.Line)
		builder.optionalCount("column", value.Column)
		builder.text("rule", value.Rule, TextBound)
		builder.text("message", value.Message, messageBound)
		builder.toolLines("lines", value.Lines)
	case Failure:
		builder.text("step", value.Step, TextBound)
		builder.optionalText("where", value.Where, TextBound)
		builder.optionalText("test", value.Test, TextBound)
		builder.optionalExact("file", value.File)
		builder.optionalCount("line", value.Line)
		builder.text("message", value.Message, messageBound)
		builder.toolLines("lines", value.Lines)
		builder.optionalText("rerun", value.Rerun, TextBound)
	case Artifact:
		builder.text("step", value.Step, TextBound)
		builder.exact("name", value.Name)
		builder.count("bytes", value.Bytes)
		builder.exact("sha256", value.Sha256)
		builder.optionalText("where", value.Where, TextBound)
	case Baseline:
		builder.key("value")
		if len(value.Value) == 0 {
			return nil, fieldFinding(ReasonFieldMissing, "value")
		}
		// Compacting keeps the value on one line, as a file's one object a line needs, and refuses text
		// that isn't exactly one JSON value, so nothing can ride in beside it.
		var compacted bytes.Buffer
		if failure := json.Compact(&compacted, value.Value); failure != nil {
			return nil, &finding{reason: ReasonNotJson}
		}
		builder.buffer = append(builder.buffer, compacted.Bytes()...)
	case Event:
		builder.exact("name", value.Name)
		fields := builder.child("fields")
		for _, eventField := range value.Fields {
			fields.key(eventField.Name)
			fieldPath := joinPath(fields.path, eventField.Name)
			switch fieldValue := eventField.Value.(type) {
			case EventString:
				fields.buffer = appendString(fields.buffer, encoder.free(string(fieldValue), TextBound))
			case EventNumber:
				fields.buffer = fields.appendNumber(fields.buffer, float64(fieldValue), fieldPath)
			case EventBoolean:
				fields.buffer = strconv.AppendBool(fields.buffer, bool(fieldValue))
			default:
				encoder.fail(fieldFinding(ReasonFieldWrongType, fieldPath))
				fields.buffer = append(fields.buffer, "null"...)
			}
		}
		builder.nested("fields", fields)
	case Declaration:
		commands := builder.child("commands")
		for _, declared := range value.Commands {
			command := commands.child(string(declared.Command))
			command.objects("steps", len(declared.Steps), func(index int, step *objectBuilder) {
				step.text("name", declared.Steps[index].Name, TextBound)
				step.exact("phase", string(declared.Steps[index].Phase))
				step.optionalText("description", declared.Steps[index].Description, TextBound)
				step.trueOnly("gates", declared.Steps[index].Gates)
			})
			commands.nested(string(declared.Command), command)
		}
		builder.nested("commands", commands)
		if value.ProjectCommands != nil {
			// A command's name is what a person types, held to its grammar where it is declared, so it is written as
			// given.
			builder.objects("projectCommands", len(value.ProjectCommands), func(index int, command *objectBuilder) {
				command.exact("name", value.ProjectCommands[index].Name)
				command.text("description", value.ProjectCommands[index].Description, TextBound)
			})
		}
		if value.Generators != nil {
			// A generator's name is what a person types, held to its grammar where it is declared, so it is written as
			// given.
			builder.objects("generators", len(value.Generators), func(index int, generator *objectBuilder) {
				generator.exact("name", value.Generators[index].Name)
				generator.text("description", value.Generators[index].Description, TextBound)
			})
		}
		builder.textMap("toolchains", value.Toolchains)
		builder.texts("inputs", value.Inputs, TextBound)
		builder.objects("metrics", len(value.Metrics), func(index int, metric *objectBuilder) {
			metric.text("name", value.Metrics[index].Name, TextBound)
			metric.text("unit", value.Metrics[index].Unit, TextBound)
			metric.exact("better", string(value.Metrics[index].Better))
		})
		events := builder.child("events")
		for _, declared := range value.Events {
			fields := events.child(declared.Name)
			for _, declaredField := range declared.Fields {
				fields.exact(declaredField.Name, string(declaredField.Type))
			}
			events.nested(declared.Name, fields)
		}
		builder.nested("events", events)
		if value.Install != nil {
			// An install names files and modules a runner installs exactly, so its text is written as given, never cut:
			// a module cut short would name another, and the reader's check refuses one past its bound instead.
			install := builder.child("install")
			install.exactTexts("paths", value.Install.Paths)
			install.objects("modules", len(value.Install.Modules), func(index int, module *objectBuilder) {
				module.exact("system", string(value.Install.Modules[index].System))
				module.exact("name", value.Install.Modules[index].Name)
				module.exact("version", value.Install.Modules[index].Version)
			})
			if value.Install.Command != nil {
				// A runner runs the command exactly, so an argument cut short would run something else.
				install.exactTexts("command", value.Install.Command)
			}
			builder.nested("install", install)
		}
		// A cache and a secret pattern name paths a runner acts on, held to their grammar where they are declared, so
		// each is written as given.
		if value.Caches != nil {
			builder.exactTexts("caches", value.Caches)
		}
		if value.Secrets != nil {
			builder.exactTexts("secrets", value.Secrets)
		}
	case Integration:
		builder.exact("tree", value.Tree)
		builder.text("message", value.Message, messageBound)
		if value.MeasureSkipped != nil {
			builder.objects("measureSkipped", len(value.MeasureSkipped), func(index int, skipped *objectBuilder) {
				skipped.text("step", value.MeasureSkipped[index].Step, TextBound)
				// Written as a StepEnded's reason is, so the same reason reads the same in both.
				skipped.optionalLine("reason", &value.MeasureSkipped[index].Reason)
			})
		}
	case End:
		builder.exact("outcome", string(value.Outcome))
		builder.number("seconds", value.Seconds)
		builder.optionalText("reason", value.Reason, messageBound)
	}
	if encoder.failed != nil {
		return nil, encoder.failed
	}
	return builder.close(), nil
}

// objectValue reads a pointer to an object as the object it points to, since a pointer to one of this
// package's types carries its methods too and so is an Object as well.
func objectValue(object Object) (Object, bool) {
	if object == nil {
		return nil, false
	}
	reflected := reflect.ValueOf(object)
	if reflected.Kind() != reflect.Pointer {
		return object, true
	}
	if reflected.IsNil() {
		return nil, false
	}
	pointed, isObject := reflected.Elem().Interface().(Object)
	return pointed, isObject
}
