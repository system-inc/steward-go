package report

import "encoding/json"

// decodeObject builds the typed value of an object that already passed its shape, so every field it reads
// is there and of its type. A collection the object holds is never nil, even empty, so a reader can tell a
// field written empty from one absent.
func decodeObject(objectType ObjectType, object *jsonValue, text []byte) Object {
	switch objectType {
	case TypeBegin:
		begin := Begin{
			Command:    Command(object.member("command").text),
			Project:    object.member("project").text,
			Commit:     optionalText(object.member("commit")),
			Base:       optionalText(object.member("base")),
			ReplayOnly: object.member("replayOnly") != nil,
		}
		if steps := object.member("steps"); steps != nil {
			begin.Steps = texts(steps)
		}
		// Taken from the earlier standard's event when the Begin names its run by that, which no caller sees.
		if runReason := beginRunReason(object); runReason != "" {
			begin.RunReason = new(runReason)
		}
		return begin
	case TypeMachine:
		return Machine{
			Model:                  optionalText(object.member("model")),
			Chip:                   optionalText(object.member("chip")),
			Cores:                  optionalCount(object.member("cores")),
			MemoryBytes:            optionalCount(object.member("memoryBytes")),
			OperatingSystem:        optionalText(object.member("os")),
			OperatingSystemVersion: optionalText(object.member("osVersion")),
			Load:                   optionalNumber(object.member("load")),
			Toolchains:             optionalTextMap(object.member("toolchains")),
		}
	case TypeStepStarted:
		return StepStarted{Name: object.member("name").text, Phase: Phase(object.member("phase").text)}
	case TypeStepEnded:
		ended := StepEnded{
			Name:    object.member("name").text,
			Phase:   Phase(object.member("phase").text),
			Outcome: StepOutcome(object.member("outcome").text),
			Seconds: object.member("seconds").float(),
			Reason:  optionalText(object.member("reason")),
			Scope:   optionalText(object.member("scope")),
		}
		if replayedFrom := object.member("replayedFrom"); replayedFrom != nil {
			ended.ReplayedFrom = &ReplayedFrom{
				Commit:                   replayedFrom.member("commit").text,
				RunReason:                RunReason(replayedFrom.member("runReason").text),
				RecordedAtInMilliseconds: count(replayedFrom.member("recordedAtInMilliseconds")),
			}
		}
		if parts := object.member("parts"); parts != nil {
			ended.Parts = make([]Part, 0, len(parts.items))
			for _, part := range parts.items {
				ended.Parts = append(ended.Parts, Part{
					Name:    part.member("name").text,
					Seconds: part.member("seconds").float(),
					Beside:  part.member("beside") != nil,
				})
			}
		}
		return ended
	case TypeUnitEnded:
		unit := UnitEnded{
			Step:    object.member("step").text,
			Name:    object.member("name").text,
			Outcome: StepOutcome(object.member("outcome").text),
			Seconds: object.member("seconds").float(),
			Why:     optionalText(object.member("why")),
			Reason:  optionalText(object.member("reason")),
		}
		if shard := object.member("shard"); shard != nil {
			unit.Shard = &Shard{Index: count(shard.member("index")), Of: count(shard.member("of"))}
		}
		if slowest := object.member("slowest"); slowest != nil {
			unit.Slowest = &Slowest{Name: slowest.member("name").text, Seconds: slowest.member("seconds").float()}
		}
		return unit
	case TypeCount:
		return Count{
			Name:  object.member("name").text,
			Value: count(object.member("value")),
			Step:  optionalText(object.member("step")),
		}
	case TypeMetric:
		return Metric{
			Name:     object.member("name").text,
			Value:    optionalNumber(object.member("value")),
			Unit:     object.member("unit").text,
			Better:   Better(object.member("better").text),
			Measured: Measurement(object.member("measured").text),
		}
	case TypeFinding:
		finding := Finding{
			Step:    object.member("step").text,
			File:    optionalText(object.member("file")),
			Line:    optionalCount(object.member("line")),
			Column:  optionalCount(object.member("column")),
			Rule:    object.member("rule").text,
			Message: object.member("message").text,
		}
		if lines := object.member("lines"); lines != nil {
			finding.Lines = texts(lines)
		}
		return finding
	case TypeFailure:
		failure := Failure{
			Step:    object.member("step").text,
			Where:   optionalText(object.member("where")),
			Test:    optionalText(object.member("test")),
			File:    optionalText(object.member("file")),
			Line:    optionalCount(object.member("line")),
			Message: object.member("message").text,
			Rerun:   optionalText(object.member("rerun")),
		}
		if lines := object.member("lines"); lines != nil {
			failure.Lines = texts(lines)
		}
		return failure
	case TypeArtifact:
		return Artifact{
			Step:   object.member("step").text,
			Name:   object.member("name").text,
			Bytes:  count(object.member("bytes")),
			Sha256: object.member("sha256").text,
			Where:  optionalText(object.member("where")),
		}
	case TypeBaseline:
		value := object.member("value")
		return Baseline{Value: json.RawMessage(append([]byte(nil), text[value.start:value.end]...))}
	case TypeEvent:
		fields := object.member("fields")
		event := Event{Name: object.member("name").text, Fields: make([]EventField, 0, len(fields.members))}
		for _, member := range fields.members {
			event.Fields = append(event.Fields, EventField{Name: member.key, Value: eventValue(member.value)})
		}
		return event
	case TypeDeclaration:
		return decodeDeclaration(object)
	case TypeIntegration:
		return decodeIntegration(object)
	case TypeEnd:
		end := End{Outcome: Outcome(object.member("outcome").text), Seconds: object.member("seconds").float()}
		if reason := object.member("reason"); reason != nil {
			end.Reason = &reason.text
		}
		return end
	}
	// Unreachable: checkObjectShape admits only the types above.
	return nil
}

func decodeIntegration(object *jsonValue) Integration {
	integration := Integration{Tree: object.member("tree").text, Message: object.member("message").text}
	if measureSkipped := object.member("measureSkipped"); measureSkipped != nil {
		integration.MeasureSkipped = make([]MeasureSkip, 0, len(measureSkipped.items))
		for _, skipped := range measureSkipped.items {
			integration.MeasureSkipped = append(integration.MeasureSkipped, MeasureSkip{
				Step:   skipped.member("step").text,
				Reason: skipped.member("reason").text,
			})
		}
	}
	return integration
}

func decodeDeclaration(object *jsonValue) Declaration {
	commands := object.member("commands")
	declaration := Declaration{
		Commands:   make([]DeclaredCommand, 0, len(commands.members)),
		Toolchains: optionalTextMap(object.member("toolchains")),
		Inputs:     texts(object.member("inputs")),
	}
	for _, member := range commands.members {
		steps := member.value.member("steps")
		declared := DeclaredCommand{Command: Command(member.key), Steps: make([]DeclaredStep, 0, len(steps.items))}
		for _, step := range steps.items {
			declared.Steps = append(declared.Steps, DeclaredStep{
				Name:        step.member("name").text,
				Phase:       Phase(step.member("phase").text),
				Description: optionalText(step.member("description")),
				Gates:       step.member("gates") != nil,
			})
		}
		declaration.Commands = append(declaration.Commands, declared)
	}
	if projectCommands := object.member("projectCommands"); projectCommands != nil {
		declaration.ProjectCommands = make([]DeclaredProjectCommand, 0, len(projectCommands.items))
		for _, command := range projectCommands.items {
			declaration.ProjectCommands = append(declaration.ProjectCommands, DeclaredProjectCommand{
				Name:        command.member("name").text,
				Description: command.member("description").text,
			})
		}
	}
	if generators := object.member("generators"); generators != nil {
		declaration.Generators = make([]DeclaredGenerator, 0, len(generators.items))
		for _, generator := range generators.items {
			declaration.Generators = append(declaration.Generators, DeclaredGenerator{
				Name:        generator.member("name").text,
				Description: generator.member("description").text,
			})
		}
	}
	metrics := object.member("metrics")
	declaration.Metrics = make([]DeclaredMetric, 0, len(metrics.items))
	for _, metric := range metrics.items {
		declaration.Metrics = append(declaration.Metrics, DeclaredMetric{
			Name:   metric.member("name").text,
			Unit:   metric.member("unit").text,
			Better: Better(metric.member("better").text),
		})
	}
	events := object.member("events")
	declaration.Events = make([]DeclaredEvent, 0, len(events.members))
	for _, member := range events.members {
		declared := DeclaredEvent{Name: member.key, Fields: make([]DeclaredField, 0, len(member.value.members))}
		for _, declaredField := range member.value.members {
			declared.Fields = append(declared.Fields, DeclaredField{Name: declaredField.key, Type: FieldType(declaredField.value.text)})
		}
		declaration.Events = append(declaration.Events, declared)
	}
	if install := object.member("install"); install != nil {
		modules := install.member("modules")
		declaration.Install = &Install{Paths: texts(install.member("paths")), Modules: make([]InstallModule, 0, len(modules.items))}
		for _, module := range modules.items {
			declaration.Install.Modules = append(declaration.Install.Modules, InstallModule{
				System:  ModuleSystem(module.member("system").text),
				Name:    module.member("name").text,
				Version: module.member("version").text,
			})
		}
		if command := install.member("command"); command != nil {
			declaration.Install.Command = texts(command)
		}
	}
	if caches := object.member("caches"); caches != nil {
		declaration.Caches = texts(caches)
	}
	if secrets := object.member("secrets"); secrets != nil {
		declaration.Secrets = texts(secrets)
	}
	return declaration
}

func eventValue(value *jsonValue) EventValue {
	switch value.kind {
	case jsonString:
		return EventString(value.text)
	case jsonNumber:
		return EventNumber(value.float())
	default:
		return EventBoolean(value.boolean)
	}
}

func count(value *jsonValue) uint64 {
	number, _ := countValue(value, 0)
	return number
}

func optionalText(value *jsonValue) *string {
	if value == nil {
		return nil
	}
	return new(value.text)
}

func optionalCount(value *jsonValue) *uint64 {
	if value == nil {
		return nil
	}
	return new(count(value))
}

func optionalNumber(value *jsonValue) *float64 {
	if value == nil {
		return nil
	}
	return new(value.float())
}

func optionalTextMap(value *jsonValue) map[string]string {
	if value == nil {
		return nil
	}
	texts := make(map[string]string, len(value.members))
	for _, member := range value.members {
		texts[member.key] = member.value.text
	}
	return texts
}

func texts(value *jsonValue) []string {
	items := make([]string, 0, len(value.items))
	for _, item := range value.items {
		items = append(items, item.text)
	}
	return items
}
