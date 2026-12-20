package steward

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// libraryModule is the module path the library's packages are imported by, as the repository's go.mod names it.
const libraryModule = "github.com/system-inc/steward-go"

// wholesaleReaders are the functions that hand the whole environment on rather than read a variable of it by name:
// FromProcess builds the Environment from the process's, RunTool hands a tool the run's variables, the machine's reads
// and gotest's RunGoWithVariables start a program with the process's own, submit's Command and preflightCheck hand the author's to the preflight kit's own run, and
// entry's Problems hands the process's own, every STEWARD_ variable left out, to the entry it runs, run hands its
// command the steward's own beside its share's, a measure or a test of a heavy tier sets its share's among the run's, a project's own command
// hands its heavy work the steward's own beside its share's and its tools the variables it runs with, and a verify's
// verdict keys each variable the project
// declares, as Context.Variable reads them, and hands its keeper the run's own for the programs it runs, as the step
// verdicts' policy hands theirs, and a step's key and its kept reads read each of the project's variables a step
// declares or read by its name, as Context.Variable does. A variable is named only where it is read by name, so these
// read none.
var wholesaleReaders = []string{
	"FromProcess", "runMachineCommand", "Context.RunTool", "RunGoWithVariables", "Command",
	"preflightCheck", "Problems", "runCommandHeld", "commandRun.takeShare", "ProjectCommandContext.WithPoolShare",
	"ProjectCommandContext.RunTool",
	"commandRun.verdictInputs", "commandRun.readStepVerdictPolicy", "commandRun.projectVariable",
}

// TestTheDeclarationNamesEveryVariableTheLibraryReads type-checks every package of the library from its source, finds
// each read of the environment by name, and holds the names read to the ones every declaration names before the
// project's own, both ways: a read added without naming it, and a name kept that nothing reads, each fail. A read by
// name is os.Getenv or os.LookupEnv, or Environment.variable, the one way the library reads a variable of the run's
// Environment; Context.Variable's names are the project's, which it declares. Every other touch of the run's whole
// Environment.Variables, or of os.Environ, is held to wholesaleReaders, so a read can't go around the ones it finds. A
// name must be a constant, or each of a package-level list of constants a loop reads, so the check reads it.
func TestTheDeclarationNamesEveryVariableTheLibraryReads(t *testing.T) {
	t.Parallel()
	checker := &libraryChecker{fileSet: token.NewFileSet(), root: "..", checked: map[string]*checkedPackage{}}
	directories, failure := checker.packageDirectories()
	if failure != nil {
		t.Fatal(failure)
	}
	read := map[string][]string{}
	for _, directory := range directories {
		checked := checker.check(path.Join(libraryModule, directory), filepath.Join(checker.root, directory))
		for _, problem := range checked.environmentReads(checker.fileSet, read) {
			t.Error(problem)
		}
	}
	// The pool's variables are read by name too, and named in no declaration, since only run, measure's pool and the
	// project's own commands read them (poolVariables).
	declared := slices.Concat(stewardVariables, libraryVariables, poolVariables)
	// A retired variable is read only to refuse it (retiredVariableProblem), so no declaration names it.
	for _, name := range slices.Sorted(maps.Keys(read)) {
		if !slices.Contains(declared, name) && !slices.Contains(retiredVariables, name) {
			t.Errorf("the library reads %s, at %s, and every declaration's inputs leave it out; name it in libraryVariables", name, strings.Join(read[name], ", "))
		}
	}
	for _, name := range declared {
		if _, isRead := read[name]; !isRead {
			t.Errorf("every declaration names %s as an input, and nothing in the library reads it", name)
		}
	}
	if !slices.IsSorted(libraryVariables) {
		t.Errorf("libraryVariables are %q, and a declaration names them sorted", libraryVariables)
	}
}

// libraryChecker type-checks the library's packages from their source, each once. A standard package is imported as
// an empty one, and the errors that leaves are passed over: the check reads only the library's own names, its
// constants, its fields and its methods, which need nothing of the standard library's.
type libraryChecker struct {
	fileSet *token.FileSet
	root    string
	checked map[string]*checkedPackage
}

type checkedPackage struct {
	files []*ast.File
	info  *types.Info
	types *types.Package
}

// packageDirectories are the library's package directories under the repository's root: each holding Go files but
// tests, except the commands, which are projects of the library's, the pinned libraries and test data.
func (checker *libraryChecker) packageDirectories() ([]string, error) {
	directories := []string{}
	walked := filepath.WalkDir(checker.root, func(place string, entry os.DirEntry, failure error) error {
		if failure != nil {
			return failure
		}
		relative, _ := filepath.Rel(checker.root, place)
		relative = filepath.ToSlash(relative)
		if entry.IsDir() && (relative == "command" || relative == "libraries" || entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".")) && relative != "." {
			return filepath.SkipDir
		}
		if !entry.IsDir() && strings.HasSuffix(relative, ".go") && !strings.HasSuffix(relative, "_test.go") {
			if directory := path.Dir(relative); directory != "." && !slices.Contains(directories, directory) {
				directories = append(directories, directory)
			}
		}
		return nil
	})
	return directories, walked
}

func (checker *libraryChecker) Import(importPath string) (*types.Package, error) {
	return checker.ImportFrom(importPath, "", 0)
}

func (checker *libraryChecker) ImportFrom(importPath string, _ string, _ types.ImportMode) (*types.Package, error) {
	relative, own := strings.CutPrefix(importPath, libraryModule+"/")
	if !own {
		empty := types.NewPackage(importPath, path.Base(importPath))
		empty.MarkComplete()
		return empty, nil
	}
	// An import path is the module's path and then the package's directory from the module's root, the directory
	// above the root the walk begins at, so a name read by another package's constant, the pool's, is read.
	return checker.check(importPath, filepath.Join(checker.root, "..", filepath.FromSlash(relative))).types, nil
}

// check type-checks the package in directory, every Go file but its tests, whatever its build constraints, so a read
// on any platform is found.
func (checker *libraryChecker) check(importPath string, directory string) *checkedPackage {
	if checked, seen := checker.checked[importPath]; seen {
		return checked
	}
	checked := &checkedPackage{info: &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}}
	checker.checked[importPath] = checked
	entries, _ := os.ReadDir(directory)
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		if file, failure := parser.ParseFile(checker.fileSet, filepath.Join(directory, entry.Name()), nil, 0); failure == nil {
			checked.files = append(checked.files, file)
		}
	}
	config := types.Config{Importer: checker, Error: func(error) {}}
	checked.types, _ = config.Check(importPath, checker.fileSet, checked.files, checked.info)
	return checked
}

// environmentReads adds each variable the package reads by name to read, with where, and answers each read whose
// name the check can't read and each touch of the whole environment outside wholesaleReaders.
func (checked *checkedPackage) environmentReads(fileSet *token.FileSet, read map[string][]string) []string {
	lists := checked.constantLists()
	problems := []string{}
	for _, file := range checked.files {
		for _, declaration := range file.Decls {
			function := ""
			if declared, isFunction := declaration.(*ast.FuncDecl); isFunction {
				function = functionName(declared)
			}
			// ranged are the loop variables that take each of a package-level list of constants.
			ranged := map[types.Object][]string{}
			ast.Inspect(declaration, func(node ast.Node) bool {
				where := func() string { return fileSet.Position(node.Pos()).String() }
				switch typed := node.(type) {
				case *ast.RangeStmt:
					if value, isIdent := typed.Value.(*ast.Ident); isIdent {
						if list, isIdent := typed.X.(*ast.Ident); isIdent {
							if names, isList := lists[checked.info.Uses[list]]; isList {
								ranged[checked.info.Defs[value]] = names
							}
						}
					}
				case *ast.CallExpr:
					selector, isSelector := typed.Fun.(*ast.SelectorExpr)
					if !isSelector || len(typed.Args) == 0 {
						return true
					}
					switch {
					case checked.isPackageCall(selector, "os", "Getenv", "LookupEnv"), checked.isEnvironmentMethod(selector, "variable") && function != "Context.Variable":
						names := checked.namesOf(typed.Args[0], ranged)
						if names == nil {
							problems = append(problems, where()+": the environment is read by a name the check can't read; read it by a constant, or a package-level list of them")
						}
						for _, name := range names {
							read[name] = append(read[name], where())
						}
					}
				case *ast.SelectorExpr:
					wholesale := checked.isPackageCall(typed, "os", "Environ") || checked.isEnvironmentField(typed, "Variables")
					if wholesale && function != "Environment.variable" && !slices.Contains(wholesaleReaders, function) {
						problems = append(problems, where()+": the whole environment is touched in "+function+"; read a variable of it by name through Environment.variable or os.Getenv, or name the function in wholesaleReaders if it hands the whole environment on")
					}
				}
				return true
			})
		}
	}
	return problems
}

// constantLists are the package-level variables set to a list of string constants, each to its names.
func (checked *checkedPackage) constantLists() map[types.Object][]string {
	lists := map[types.Object][]string{}
	for _, file := range checked.files {
		for _, declaration := range file.Decls {
			general, isGeneral := declaration.(*ast.GenDecl)
			if !isGeneral || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				for index, name := range value.Names {
					if index >= len(value.Values) {
						continue
					}
					literal, isLiteral := value.Values[index].(*ast.CompositeLit)
					if !isLiteral {
						continue
					}
					names := []string{}
					for _, element := range literal.Elts {
						constantValue := checked.info.Types[element].Value
						if constantValue == nil || constantValue.Kind() != constant.String {
							names = nil
							break
						}
						names = append(names, constant.StringVal(constantValue))
					}
					if names != nil {
						lists[checked.info.Defs[name]] = names
					}
				}
			}
		}
	}
	return lists
}

// namesOf are the names an argument holds: its constant, or each name of the list a loop takes it from, nil when it
// is neither.
func (checked *checkedPackage) namesOf(argument ast.Expr, ranged map[types.Object][]string) []string {
	if constantValue := checked.info.Types[argument].Value; constantValue != nil && constantValue.Kind() == constant.String {
		return []string{constant.StringVal(constantValue)}
	}
	if identifier, isIdent := argument.(*ast.Ident); isIdent {
		return ranged[checked.info.Uses[identifier]]
	}
	return nil
}

// isPackageCall says whether selector names one of names in the standard package at importPath.
func (checked *checkedPackage) isPackageCall(selector *ast.SelectorExpr, importPath string, names ...string) bool {
	identifier, isIdent := selector.X.(*ast.Ident)
	if !isIdent || !slices.Contains(names, selector.Sel.Name) {
		return false
	}
	imported, isPackage := checked.info.Uses[identifier].(*types.PkgName)
	return isPackage && imported.Imported().Path() == importPath
}

// isEnvironmentMethod says whether selector names the method of the run's Environment called name.
func (checked *checkedPackage) isEnvironmentMethod(selector *ast.SelectorExpr, name string) bool {
	selection := checked.info.Selections[selector]
	return selection != nil && selection.Kind() == types.MethodVal && selection.Obj().Name() == name && isEnvironment(selection.Recv())
}

// isEnvironmentField says whether selector names the field of the run's Environment called name.
func (checked *checkedPackage) isEnvironmentField(selector *ast.SelectorExpr, name string) bool {
	selection := checked.info.Selections[selector]
	return selection != nil && selection.Kind() == types.FieldVal && selection.Obj().Name() == name && isEnvironment(selection.Recv())
}

// isEnvironment says whether a type is steward's Environment, or a pointer to it.
func isEnvironment(given types.Type) bool {
	if pointer, isPointer := given.(*types.Pointer); isPointer {
		given = pointer.Elem()
	}
	named, isNamed := given.(*types.Named)
	return isNamed && named.Obj().Name() == "Environment" && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == libraryModule+"/steward"
}

// functionName is a function's name, a method's after its receiver's type: Context.Variable.
func functionName(declared *ast.FuncDecl) string {
	if declared.Recv == nil || len(declared.Recv.List) == 0 {
		return declared.Name.Name
	}
	receiver := declared.Recv.List[0].Type
	if star, isStar := receiver.(*ast.StarExpr); isStar {
		receiver = star.X
	}
	if identifier, isIdent := receiver.(*ast.Ident); isIdent {
		return identifier.Name + "." + declared.Name.Name
	}
	return declared.Name.Name
}
