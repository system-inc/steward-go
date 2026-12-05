// Runs the verb a command line names, writes its record, and answers the exit code (contract/Verbs.md): the skeleton
// every project's steward runs on, so a project's own steward holds only its own steps and calls run.

import * as NodeFileSystem from 'node:fs';
import * as NodePath from 'node:path';

import { oneLine } from '../record/Encode.ts';
import type { Failure, Landing, Machine, Outcome, Verb as RecordVerb } from '../record/Objects.ts';
import type { RecordObject } from '../record/Objects.ts';
import { relativeToRoots } from '../record/Roots.ts';
import type { ByteSink } from '../record/Writer.ts';
import { RecordWriter } from '../record/Writer.ts';
import type { Invocation } from './Arguments.ts';
import { FlagDryRun, parseArguments, RecordToLog, validateProject, writeHelp } from './Arguments.ts';
import { readHead } from './Checkout.ts';
import { FirstParentStepName, orderedSteps } from './FirstParent.ts';
import type { RunState } from './Context.ts';
import { causeOf, Context } from './Context.ts';
import { declarationOf, explainRecordAt, describeDeclaration } from './Explain.ts';
import type { Inputs } from './Inputs.ts';
import { readInputs, VariableCandidate, VariableReplay } from './Inputs.ts';
import { readMachine } from './Machine.ts';
import { messageOf, NotNow, Refuse, Skip } from './Outcomes.ts';
import { LineGuard, plain, writeText } from './Output.ts';
import type { Environment, Project, Step, StepVerdict, Verb } from './Project.ts';

// Each outcome's exit code, contract/Verbs.md's Exit codes.
export const ExitCodes: ReadonlyMap<Outcome, number> = new Map<Outcome, number>([
    ['Passed', 0],
    ['Failed', 1],
    ['Refused', 2],
    ['NotNow', 75],
    ['TimedOut', 124],
]);

function exitCodeOf(outcome: Outcome): number {
    return ExitCodes.get(outcome) ?? 1;
}

// Runs the verb its arguments name, writes its record, and answers the exit code: 0 Passed, 1 Failed, 2 Refused, 75
// NotNow, 124 TimedOut. It reads nothing of the process but what environment holds.
export async function run(project: Project, argumentsGiven: ReadonlyArray<string>, environment: Environment): Promise<number> {
    const output = new LineGuard(environment.standardOutput);
    const parsed = parseArguments(project, argumentsGiven);
    const refuse = function (problem: string): number {
        writeText(environment.standardError, 'steward: refused: ' + problem + '\n');
        return exitCodeOf('Refused');
    };

    // Help beside a verb the project doesn't hold, or an argument it doesn't know, isn't help: the run is refused, and
    // where a verb is named its record says so below.
    if(parsed.help && parsed.verbProblem === undefined && parsed.argumentProblem === undefined) {
        writeHelp(output.lineStart, project, parsed);
        return exitCodeOf('Passed');
    }
    // With no verb there is no Begin to write, so the refusal is said on standard error alone.
    if(parsed.verb === undefined) {
        return refuse(parsed.verbProblem ?? 'no verb was given');
    }
    if(!NodePath.isAbsolute(environment.workingDirectory)) {
        return refuse("the working directory couldn't be read, and it is the project's root");
    }
    const opened = openRecord(parsed.recordDestination, environment, output);
    if(opened.problem !== undefined) {
        return refuse(opened.problem);
    }
    const roots = rootsOf(environment.workingDirectory);
    // The writer is the one place every text a record holds passes through, whichever code built it, so the project's
    // root comes out there: a step's own Failure as surely as an error the skeleton words.
    opened.writer.setRoots(roots);

    const verbRun = new VerbRun(project, environment, output, opened.writer, parsed, parsed.verb, roots);
    // A crash no step's promise holds fails the step it happens in, or, outside any step, the run, which still ends with
    // its End rather than a record cut off.
    const stopListening = environment.crashes?.listen((error) => verbRun.crashed(error));
    let outcome: Outcome;
    try {
        outcome = await verbRun.execute();
        if(outcome === 'Passed' && verbRun.crashedOutside) {
            outcome = 'Failed';
        }
    }
    finally {
        stopListening?.();
    }
    if(outcome === 'Passed' && verbRun.recordFailure !== undefined) {
        outcome = 'Failed';
    }
    verbRun.say(parsed.word + ' ' + outcome + ' in ' + verbRun.secondsSince(verbRun.started).toFixed(1) + 's');
    const judgedNothing = outcome === 'Refused' || outcome === 'NotNow' || outcome === 'TimedOut';
    verbRun.write({
        type: 'End',
        outcome: outcome,
        seconds: verbRun.secondsSince(verbRun.started),
        // Every such outcome sets a reason, and a record still says something if one doesn't.
        ...(judgedNothing ? { reason: verbRun.endReason ?? 'the run ended without judging, and no reason was kept' } : {}),
    });
    try {
        opened.writer.close();
    }
    catch(error) {
        verbRun.noteRecordFailure(error);
    }
    try {
        opened.close();
    }
    catch(error) {
        verbRun.noteRecordFailure(error);
    }
    if(outcome === 'Passed' && verbRun.recordFailure !== undefined) {
        outcome = 'Failed';
    }
    return exitCodeOf(outcome);
}

// The project's root as the machine may spell it in a tool's words: as it was handed, and as the path its links
// resolve to, such as macOS's /private/var for /var, when that differs.
function rootsOf(root: string): string[] {
    const roots = [root];
    try {
        const resolved = NodeFileSystem.realpathSync(root);
        if(resolved !== root) {
            roots.push(resolved);
        }
    }
    catch {
        // A root that can't be resolved is spelled only as it was handed.
    }
    return roots;
}

// Opens the record's destination: framed on standard output for Log, or when none is named and standard output isn't a
// terminal; plain lines in a file for a path; kept back from a person's terminal otherwise, through a writer that
// still holds every object to the contract.
function openRecord(
    destination: string | undefined,
    environment: Environment,
    output: LineGuard,
): { readonly writer: RecordWriter; readonly close: () => void; readonly problem: undefined } | { readonly problem: string } {
    const closeNothing = function (): void {};
    if(destination === undefined && environment.standardOutputIsTerminal) {
        return { writer: RecordWriter.toFile({ write: function () {} }), close: closeNothing, problem: undefined };
    }
    if(destination === undefined || destination === RecordToLog) {
        return { writer: RecordWriter.toLog(output.lineStart), close: closeNothing, problem: undefined };
    }
    const path = NodePath.isAbsolute(destination) ? destination : NodePath.join(environment.workingDirectory, destination);
    let descriptor: number;
    try {
        descriptor = NodeFileSystem.openSync(path, 'w');
    }
    catch(error) {
        return { problem: "the record's file " + JSON.stringify(destination) + " can't be written: " + causeOf(error) };
    }
    const file: ByteSink = {
        write: function (bytes: Uint8Array): void {
            let written = 0;
            while(written < bytes.length) {
                written += NodeFileSystem.writeSync(descriptor, bytes, written);
            }
        },
    };
    return {
        writer: RecordWriter.toFile(file),
        close: function (): void {
            NodeFileSystem.closeSync(descriptor);
        },
        problem: undefined,
    };
}

// How a step's run settled: it returned a verdict, it threw, or the verb's deadline passed first.
type StepSettled =
    | { readonly kind: 'Returned'; readonly verdict: StepVerdict | undefined }
    | { readonly kind: 'Threw'; readonly thrown: unknown }
    | { readonly kind: 'Deadline' }
    | { readonly kind: 'Crashed'; readonly error: unknown };

// The longest delay one timer holds; Node runs a longer one at once.
const timerMillisecondsMost = 2147483647;

// Calls done after milliseconds, chaining timers past the longest one holds, and answers how to cancel it.
function after(milliseconds: number, done: () => void): () => void {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const wait = function (left: number): void {
        timer = setTimeout(function () {
            if(left > timerMillisecondsMost) {
                wait(left - timerMillisecondsMost);
                return;
            }
            done();
        }, Math.min(left, timerMillisecondsMost));
    };
    wait(milliseconds);
    return function (): void {
        clearTimeout(timer);
    };
}

// One run of one verb: what it was asked, where its record goes, and what its steps left for after the last of them.
class VerbRun implements RunState {
    readonly project: Project;
    readonly environment: Environment;
    readonly output: LineGuard;
    readonly writer: RecordWriter;
    readonly invocation: Invocation;
    readonly verb: RecordVerb;
    readonly held: Verb | undefined;
    readonly roots: ReadonlyArray<string>;
    readonly started: number;
    inputs: Inputs = { event: 'Ask', replay: 'Kept' };
    landing: Landing | undefined = undefined;
    readonly generatedChanged: string[] = [];
    // The first object the skeleton couldn't write. A record that doesn't read whole is no record, so a run that would
    // pass doesn't.
    recordFailure: unknown = undefined;
    // Hands a crash to the step running now, and is absent between steps.
    stepCrashed: ((error: unknown) => void) | undefined = undefined;
    // Whether a crash came while no step ran: the run then ends Failed, whatever its steps said.
    crashedOutside = false;
    // Why a run that judged nothing ended: the first refusal, hold or deadline, written as End's reason, since such a
    // run has no Failure to say it.
    endReason: string | undefined = undefined;
    // How many of the project's own steps passed or replayed. A run that judged none of them, every one skipped by
    // whatever skipped it, is Refused, since it never reads green.
    judgedSteps = 0;
    // Whether any step ended Skipped, so a landing asked for is held back rather than landed on a partial judgment.
    stepSkipped = false;
    // The machine read as the run began, and the way to stop what is still being read. Both absent for a run that
    // reads no machine.
    machineRead: Promise<Machine | undefined> | undefined = undefined;
    readonly stopMachineRead = new AbortController();

    constructor(project: Project, environment: Environment, output: LineGuard, writer: RecordWriter, invocation: Invocation, verb: RecordVerb, roots: ReadonlyArray<string>) {
        this.project = project;
        this.environment = environment;
        this.output = output;
        this.writer = writer;
        this.invocation = invocation;
        this.verb = verb;
        this.held = invocation.held;
        this.roots = roots;
        this.started = environment.now();
    }

    // Hands a crash no step's promise held to the step running now, or, between steps, fails the run.
    crashed(error: unknown): void {
        if(this.stepCrashed !== undefined) {
            this.stepCrashed(error);
            return;
        }
        if(!this.crashedOutside) {
            this.crashedOutside = true;
            writeText(this.environment.standardError, 'steward ' + this.invocation.word + ': crashed outside any step, so the run fails: ' + this.relative(messageOf(error)) + '\n');
        }
    }

    // Keeps the first reason a run ended without judging, and later ones only on standard error.
    because(reason: string): void {
        if(this.endReason === undefined) {
            this.endReason = reason;
        }
    }

    // Text a step built, readied for a person's terminal: the project's root taken out, as the record's writer takes
    // it out, and every control character shown rather than obeyed.
    relative(text: string): string {
        return plain(relativeToRoots(text, this.roots));
    }

    // Writes Begin, refuses what can't run, and runs the verb, answering its outcome. run writes End.
    async execute(): Promise<Outcome> {
        // The machine is read as the run begins, beside reading the inputs and the checkout, and waited for just before
        // the first step, since the record holds it before any step's object. A run refused before any step stops the
        // reads and writes no Machine, and explain, which runs no step, reads none.
        const machine = this.environment.machine;
        if(this.held !== undefined && this.verb !== 'Explain' && machine !== undefined) {
            this.machineRead = readMachine(this.stopMachineRead.signal, machine, this.project);
        }
        try {
            return await this.judge();
        }
        finally {
            this.stopMachineRead.abort();
        }
    }

    async judge(): Promise<Outcome> {
        const read = readInputs(this.environment.variables, this.environment.workingDirectory);
        this.inputs = read.inputs;
        // The commit judged is the runner's candidate when it names one, and otherwise the checkout's own HEAD, absent
        // when it can't be read rather than guessed. A candidate set but unreadable is refused below, and the
        // checkout's HEAD was never what the runner asked to judge, so Begin names neither.
        const commit = this.environment.variables.has(VariableCandidate) ? read.inputs.candidate : readHead(this.environment.workingDirectory);
        this.write({ type: 'Begin', verb: this.verb, project: this.project.name, ...(commit !== undefined ? { commit: commit } : {}) });
        if(this.verb === 'Explain') {
            this.write(declarationOf(this.project));
        }
        for(const problem of [this.invocation.verbProblem, this.invocation.argumentProblem, validateProject(this.project), read.problem]) {
            if(problem !== undefined) {
                writeText(this.environment.standardError, 'steward ' + this.invocation.word + ': refused: ' + problem + '\n');
                this.because(problem);
                return 'Refused';
            }
        }
        if(this.verb === 'Explain') {
            return this.explain();
        }
        return this.runSteps();
    }

    // Says the project's declaration in plain words, or, given a record, says that record in plain words. Its own
    // record holds the declaration either way, as every Explain record does; it is Refused when the record it was
    // given doesn't read.
    explain(): Outcome {
        if(this.invocation.path === '') {
            this.say(describeDeclaration(this.project.name, declarationOf(this.project)).replace(/\n$/u, ''));
            return 'Passed';
        }
        const explained = explainRecordAt(this.invocation.path, this.environment.workingDirectory);
        this.say(explained.words.replace(/\n$/u, ''));
        if(!explained.readable) {
            this.because("the record named didn't read as a record");
            return 'Refused';
        }
        return 'Passed';
    }

    // Runs the verb's steps in phase order, failing fast: once a step fails, refuses, is held or times out, every later
    // step is recorded Skipped, standing alone.
    async runSteps(): Promise<Outcome> {
        const held = this.held;
        if(held === undefined) {
            return 'Refused';
        }
        // The FirstParent step exists only on Land with a base: on any other run there is no merge to hold the candidate
        // to.
        const steps = orderedSteps(held, this.inputs.event === 'Land' && this.inputs.base !== undefined);
        const verbController = new AbortController();
        const deadline = held.deadlineMilliseconds;
        const cancelDeadline = deadline !== undefined && deadline > 0 ? after(deadline, () => verbController.abort(new Error('the deadline passed'))) : undefined;
        try {
            await this.writeMachine(verbController.signal);

            let outcome: Outcome = 'Passed';
            for(const step of steps) {
                if(outcome === 'Passed' && this.crashedOutside) {
                    outcome = 'Failed';
                }
                if(outcome !== 'Passed') {
                    this.skip(step, this.crashedOutside ? 'the steward crashed outside any step' : 'an earlier step ended the run');
                }
                else if(this.inputs.event === 'Fill' && step.phase === 'Measure') {
                    this.skip(step, 'a fill measures nothing');
                }
                else if(this.verb === 'Release' && step.phase === 'Publish' && this.invocation.flags.has(FlagDryRun)) {
                    this.skip(step, 'a dry run publishes nothing');
                }
                else if(verbController.signal.aborted) {
                    const saying = 'the deadline of ' + durationText(deadline ?? 0) + ' passed before ' + step.name + ' began';
                    writeText(this.environment.standardError, 'steward ' + this.invocation.word + ': ' + plain(saying) + '\n');
                    this.skip(step, 'the deadline passed');
                    this.because(saying);
                    outcome = 'TimedOut';
                }
                else {
                    outcome = await this.runStep(verbController.signal, step);
                }
            }

            if(outcome === 'Passed' && this.judgedSteps === 0) {
                const saying = "nothing was judged: no step of the project's own passed or replayed, every one was skipped";
                writeText(this.environment.standardError, 'steward ' + this.invocation.word + ': refused: ' + saying + '\n');
                this.because(saying);
                outcome = 'Refused';
            }
            if(outcome === 'Passed' && this.generatedChanged.length > 0) {
                // Every step did its job, so each passed; the tree they found was not the one they left, and that is the
                // verb's failure, said file by file in the Findings.
                this.say(String(this.generatedChanged.length) + " generated files changed, and the record's Generated findings name each; commit them");
                outcome = 'Failed';
            }
            if(this.landing !== undefined && outcome === 'Passed' && this.stepSkipped) {
                // The runner would land the candidate without the tree its project asked for, so the run fails rather
                // than land what wasn't judged whole.
                writeText(
                    this.environment.standardError,
                    'steward ' + this.invocation.word + ': a landing was asked for and a step was skipped, so no Landing is printed and the run fails\n',
                );
                outcome = 'Failed';
            }
            if(this.landing !== undefined && outcome === 'Passed') {
                try {
                    this.writer.write(this.landing);
                }
                catch(error) {
                    writeText(this.environment.standardError, 'steward ' + this.invocation.word + ": the landing can't be recorded: " + messageOf(error) + '\n');
                    outcome = 'Failed';
                }
            }
            return outcome;
        }
        finally {
            cancelDeadline?.();
        }
    }

    // Waits for the machine read as the run began and writes it, before any step's object. Each read is bounded on its
    // own, so the wait is at most the slowest read's bound; a verb's deadline that passes first ends the wait with no
    // Machine written, and the steps then meet the deadline themselves.
    async writeMachine(signal: AbortSignal): Promise<void> {
        const machineRead = this.machineRead;
        if(machineRead === undefined) {
            return;
        }
        const deadlinePassed = new Promise<undefined>(function (resolve) {
            if(signal.aborted) {
                resolve(undefined);
                return;
            }
            signal.addEventListener('abort', () => resolve(undefined), { once: true });
        });
        const machine = await Promise.race([machineRead, deadlinePassed]);
        if(machine !== undefined && !signal.aborted) {
            this.write(machine);
        }
        else {
            this.stopMachineRead.abort();
        }
    }

    // Runs one step, so a deadline can end the verb even when the step doesn't listen for it and a throw becomes a
    // Failed step rather than a crash with no End. It answers what the step leaves the verb's outcome as.
    async runStep(signal: AbortSignal, step: Step): Promise<Outcome> {
        this.write({ type: 'StepStarted', name: step.name, phase: step.phase });
        const began = this.environment.now();
        const context = new Context(signal, step, this, this.output);
        const settled = (async function (): Promise<StepSettled> {
            try {
                return { kind: 'Returned', verdict: await step.run(context) };
            }
            catch(thrown) {
                return { kind: 'Threw', thrown: thrown };
            }
        })();
        let stopWaiting: () => void = function () {};
        const deadlinePassed = new Promise<StepSettled>(function (resolve) {
            stopWaiting = (): void => resolve({ kind: 'Deadline' });
            if(signal.aborted) {
                stopWaiting();
                return;
            }
            signal.addEventListener('abort', stopWaiting, { once: true });
        });
        const crashed = new Promise<StepSettled>((resolve) => {
            this.stepCrashed = (error: unknown): void => resolve({ kind: 'Crashed', error: error });
        });
        const first = await Promise.race([settled, deadlinePassed, crashed]);
        signal.removeEventListener('abort', stopWaiting);
        this.stepCrashed = undefined;
        // A step that gave up because the deadline aborted its signal timed out, whatever it threw.
        const timedOut = first.kind === 'Deadline' || (first.kind === 'Threw' && signal.aborted);
        // A step cut off by the deadline may still be running; from here it writes nothing more.
        const stepRecordedFailure = context.end();
        const seconds = this.secondsSince(began);
        const deadlineText = durationText(this.held?.deadlineMilliseconds ?? 0);

        if(timedOut) {
            this.writeFailure(step, "the verb's deadline of " + deadlineText + ' passed while this step ran');
            this.endStep(step, 'Failed', seconds, '');
            writeText(this.environment.standardError, 'steward ' + this.invocation.word + ': the deadline of ' + deadlineText + ' passed during ' + plain(step.name) + '\n');
            this.because('the deadline of ' + deadlineText + ' passed during ' + step.name);
            return 'TimedOut';
        }
        if(first.kind === 'Crashed') {
            // The crash came from code the step started and left running, a timer or a promise no one awaited, so the step
            // didn't do its whole job, whatever it would have answered.
            this.writeFailure(step, 'the step crashed outside its own work: ' + messageOf(first.error));
            this.endStep(step, 'Failed', seconds, '');
            return 'Failed';
        }
        if(first.kind === 'Threw' && first.thrown instanceof Refuse) {
            // A refusal judged nothing, so the step is Skipped rather than Failed, and the run is Refused.
            this.endStep(step, 'Skipped', seconds, 'refused');
            writeText(this.environment.standardError, 'steward ' + this.invocation.word + ': refused by ' + plain(step.name) + ': ' + this.relative(first.thrown.reason) + '\n');
            this.because('refused by ' + step.name + ': ' + first.thrown.reason);
            return 'Refused';
        }
        if(first.kind === 'Threw' && first.thrown instanceof NotNow) {
            this.endStep(step, 'Skipped', seconds, 'not now');
            writeText(this.environment.standardError, 'steward ' + this.invocation.word + ': not now, said ' + plain(step.name) + ': ' + this.relative(first.thrown.reason) + '\n');
            this.because('not now, said ' + step.name + ': ' + first.thrown.reason);
            return 'NotNow';
        }
        if(stepRecordedFailure) {
            this.endStep(step, 'Failed', seconds, '');
            return 'Failed';
        }
        if(first.kind === 'Threw' && first.thrown instanceof Skip) {
            // The step doesn't belong to this run: it judged nothing, and the next step runs. A reason the writer would
            // leave empty is no reason, so the record says the step gave none.
            const reason = oneLine(first.thrown.reason) === '' ? 'the step skipped itself and gave no reason' : first.thrown.reason;
            this.endStep(step, 'Skipped', seconds, this.relative(oneLine(reason)), reason);
            return 'Passed';
        }
        if(first.kind === 'Returned' && first.verdict === 'Replayed' && this.inputs.replay === 'None') {
            // A run that reads nothing kept has no verdict to replay, so a step that says it replayed one judged nothing
            // this run can trust, and fails closed.
            this.writeFailure(step, 'the step says its verdict was replayed, and ' + VariableReplay + ' is None, so nothing kept may be replayed');
            this.endStep(step, 'Failed', seconds, '');
            return 'Failed';
        }
        if(first.kind === 'Returned' && first.verdict !== undefined && first.verdict !== 'Passed' && first.verdict !== 'Replayed') {
            // A caller the compiler didn't check, such as plain JavaScript, can answer anything; only a verdict passes.
            this.writeFailure(step, 'the step answered ' + JSON.stringify(String(first.verdict)) + ", which is no verdict: a step answers Passed, Replayed or nothing");
            this.endStep(step, 'Failed', seconds, '');
            return 'Failed';
        }
        if(first.kind === 'Returned') {
            if(first.verdict === 'Replayed') {
                this.endStep(step, 'Replayed', seconds, '');
                return 'Passed';
            }
            this.endStep(step, 'Passed', seconds, '');
            return 'Passed';
        }
        // The writer takes the project's root out of the message, as it does of every text.
        let message = first.kind === 'Threw' ? messageOf(first.thrown) : '';
        if(message.trim() === '') {
            message = 'the step failed and gave no reason';
        }
        this.writeFailure(step, message);
        this.endStep(step, 'Failed', seconds, '');
        return 'Failed';
    }

    writeFailure(step: Step, message: string): void {
        const failure: Failure = { type: 'Failure', step: step.name, message: message };
        this.write(failure);
        this.tellFailure(failure);
    }

    // Says a Failure on standard error too, since a person's terminal keeps the record back and would otherwise show a
    // failed step with no reason.
    tellFailure(failure: Failure): void {
        writeText(this.environment.standardError, 'steward ' + this.invocation.word + ': ' + plain(failure.step) + ' failed: ' + this.relative(failure.message) + '\n');
        if(failure.rerun !== undefined) {
            writeText(this.environment.standardError, '  rerun it alone: ' + this.relative(failure.rerun) + '\n');
        }
    }

    // Writes a step's end and its line on standard output: name, outcome and seconds, and saying when there is
    // something to say. A step that skipped itself gives its own reason, which its StepEnded holds.
    endStep(step: Step, outcome: 'Passed' | 'Failed' | 'Skipped' | 'Replayed', seconds: number, saying: string, stepReason?: string): void {
        this.write({ type: 'StepEnded', name: step.name, phase: step.phase, outcome: outcome, seconds: seconds, ...(stepReason !== undefined ? { reason: stepReason } : {}) });
        if((outcome === 'Passed' || outcome === 'Replayed') && step.name !== FirstParentStepName) {
            this.judgedSteps++;
        }
        if(outcome === 'Skipped') {
            this.stepSkipped = true;
        }
        const line = plain(step.name) + ' ' + outcome + ' ' + seconds.toFixed(1) + 's';
        this.say(saying === '' ? line : line + ', ' + saying);
    }

    // Records a step that didn't run, standing alone with no StepStarted, so the record shows what wasn't judged.
    skip(step: Step, reason: string): void {
        this.endStep(step, 'Skipped', 0, reason);
    }

    // Prints one line for a person on standard output, starting on a fresh line.
    say(text: string): void {
        writeText(this.output.lineStart, text + '\n');
    }

    // Writes an object the skeleton itself builds, keeping the first that fails.
    write(object: RecordObject): void {
        try {
            this.writer.write(object);
        }
        catch(error) {
            this.noteRecordFailure(error);
        }
    }

    noteRecordFailure(error: unknown): void {
        if(this.recordFailure === undefined) {
            this.recordFailure = error;
            writeText(this.environment.standardError, 'steward ' + this.invocation.word + ": the record can't be written whole: " + messageOf(error) + '\n');
        }
    }

    // The time since a moment, in seconds, never below zero, since a record refuses negative seconds and a clock can
    // step back.
    secondsSince(moment: number): number {
        return Math.max(0, (this.environment.now() - moment) / 1000);
    }
}

// A deadline in words: milliseconds under a second, seconds past it.
function durationText(milliseconds: number): string {
    if(milliseconds < 1000) {
        return String(milliseconds) + 'ms';
    }
    return String(milliseconds / 1000) + 's';
}
