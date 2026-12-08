package remote

import (
	"regexp"
	"strings"
)

// What turns Python literal resolution off (guard_pybind.go). The checks
// run on the tokens, not on the raw text: comments do not count, and a
// name counts however it is used (called, aliased, passed, stored), so
// G = globals or (exec)(...) is caught like globals() and exec(...).
//
// A file that may read or change its own names, or call its own functions,
// in ways the resolver cannot follow gets no resolution ("blind": every
// name stays unknown, as in v0.11.1). That is code that runs strings
// (exec, eval, compile, code objects, unpickling), reaches a namespace
// (globals, locals, vars(), frames, sys.modules, gc, __main__, function
// internals), changes attributes by a computed name (setattr, getattr
// with a built name, update_wrapper, argparse's namespace=), or runs code
// typed on stdin (debuggers, interactive consoles), and the modules that
// do it (inspect, importlib, pickle, pkgutil, ...).
//
// The standard modules the resolver trusts (pyStdlib) are checked name by
// name where their API can do that (pyModOnly), private names (x._name)
// are not used, module objects are not handed around, and nothing stores
// into an imported module or into an attribute the resolver relies on
// (pyHookAttr).

// pyEscMod are names that turn resolution off in any form: bare, as an
// attribute, or as an imported module (multiprocessing pickles; bltns is
// enum's name for builtins).
var pyEscMod = map[string]bool{
	"gc": true, "inspect": true, "ctypes": true, "builtins": true, "importlib": true, "runpy": true,
	"pkgutil": true, "pydoc": true, "doctest": true, "pdb": true, "ipdb": true, "pudb": true, "bdb": true,
	"IPython": true, "pickle": true, "cPickle": true, "_pickle": true, "marshal": true, "shelve": true,
	"dill": true, "cloudpickle": true, "jsonpickle": true, "joblib": true, "copyreg": true, "timeit": true,
	"cProfile": true, "rlcompleter": true, "idlelib": true, "mock": true, "unittest": true, "__main__": true,
	"__builtins__": true, "PYTHONINSPECT": true, "multiprocessing": true, "bltns": true,
}

// pyEscImport are modules whose import turns resolution off (code.interact,
// trace and profile run code in __main__, site adds module paths, sys is
// checked name by name).
var pyEscImport = map[string]bool{"code": true, "codeop": true, "trace": true, "profile": true, "site": true}

// pyEscAttr are attributes (x.NAME) and imported names (from M import NAME)
// that reach a namespace or frames, evaluate strings or run code objects,
// whatever object they are taken from (a standard module reached through
// another, tarfile.shutil, is one too): os.sys.modules, frame.f_globals,
// operator.attrgetter, typing.get_type_hints, string.Formatter().get_field
// (getattr by a dotted string), functools.update_wrapper (setattr by
// name), enum.global_enum (writes the caller's module), generator.gi_code
// (a code object: type(lambda: 0)(code, {}) runs it), sqlite3's
// load_extension, xml.sax.make_parser (imports a module by name).
var pyEscAttr = map[string]bool{
	"modules": true, "_getframe": true, "_current_frames": true, "f_globals": true, "f_locals": true,
	"f_back": true, "f_builtins": true, "tb_frame": true, "gi_frame": true, "cr_frame": true, "ag_frame": true,
	"func_globals": true, "cell_contents": true, "get_objects": true, "get_referrers": true, "get_referents": true,
	"resolve_name": true, "dictConfig": true, "fileConfig": true, "breakpointhook": true, "settrace": true,
	"setprofile": true, "settrace_all_threads": true, "setprofile_all_threads": true, "attrgetter": true,
	"deepcopy":     true, // copy.deepcopy(x, memo): memo[id(memo)] holds every original object it copied
	"methodcaller": true, "get_type_hints": true, "ForwardRef": true, "get_annotations": true,
	"singledispatch": true, "singledispatchmethod": true, "addsitedir": true, "sys": true, "excepthook": true,
	"displayhook": true, "currentframe": true, "import_module": true,
	"get_field": true, "update_wrapper": true, "global_enum": true, "get_args": true, "evaluate_forward_ref": true,
	"CodeType": true, "gi_code": true, "cr_code": true, "ag_code": true, "f_code": true, "f_trace": true,
	"co_code": true, "co_consts": true, "co_names": true, "ForkingPickler": true, "mp": true,
	"load_extension": true, "enable_load_extension": true, "make_parser": true,
}

// pyModOnly are the names a file may use of the standard modules whose
// API can reach its names by a string or run code (getattr by a dotted
// string, setattr by name, eval of annotations, exec of generated code):
// import M binds M, and M.NAME and from M import NAME must name one of
// these; M may not be imported under another name or handed around.
var pyModOnly = map[string]map[string]bool{
	"sys": pySysOK,
	"typing": pyNames("Any AnyStr Annotated AbstractSet AsyncContextManager AsyncGenerator AsyncIterable " +
		"AsyncIterator Awaitable BinaryIO ByteString Callable ChainMap ClassVar Collection Concatenate Container " +
		"ContextManager Coroutine Counter DefaultDict Deque Dict Final FrozenSet Generator Generic Hashable IO " +
		"ItemsView Iterable Iterator KeysView List Literal LiteralString Mapping MappingView Match MutableMapping " +
		"MutableSequence MutableSet NamedTuple Never NewType NoReturn NotRequired Optional OrderedDict ParamSpec " +
		"Pattern Protocol ReadOnly Required Reversible Self Sequence Set Sized SupportsAbs SupportsBytes " +
		"SupportsComplex SupportsFloat SupportsIndex SupportsInt SupportsRound Text TextIO Tuple Type TypeAlias " +
		"TypeGuard TypeIs TypeVar TypeVarTuple TypedDict Union Unpack ValuesView TYPE_CHECKING assert_never " +
		"assert_type cast dataclass_transform final get_origin no_type_check overload override reveal_type " +
		"runtime_checkable"),
	"functools": pyNames("lru_cache cache cached_property partial partialmethod reduce total_ordering cmp_to_key wraps"),
	"dataclasses": pyNames("dataclass field fields asdict astuple replace is_dataclass InitVar KW_ONLY MISSING " +
		"FrozenInstanceError Field"),
	"string": pyNames("ascii_letters ascii_lowercase ascii_uppercase digits hexdigits octdigits punctuation " +
		"printable whitespace capwords Template"),
	"enum": pyNames("Enum IntEnum StrEnum Flag IntFlag auto unique EnumMeta EnumType ReprEnum verify member " +
		"nonmember property EnumCheck FlagBoundary CONTINUOUS NAMED_FLAGS UNIQUE STRICT CONFORM EJECT KEEP"),
	"types": pyNames("SimpleNamespace MappingProxyType NoneType EllipsisType NotImplementedType GenericAlias " +
		"UnionType FunctionType LambdaType BuiltinFunctionType BuiltinMethodType GeneratorType CoroutineType " +
		"AsyncGeneratorType"),
}

func pyNames(s string) map[string]bool {
	m := map[string]bool{}
	for _, n := range strings.Fields(s) {
		m[n] = true
	}
	return m
}

// pyPrivOK are the private-looking attributes a file may use (os._exit,
// the namedtuple API); any other x._name (not of self or cls) turns
// resolution off: a module's private helpers (dataclasses._create_fn,
// typing.ForwardRef._evaluate) run strings.
var pyPrivOK = pyNames("_exit _asdict _replace _fields _make _field_defaults")

// pyHookAttr are the functions, methods and data the resolver relies on
// (or the guard's argv check does), and what they use inside: storing
// into an attribute of that name on anything, self included, turns
// resolution off (shutil.which = f, x.c_make_encoder = f after x =
// json.encoder, T.submit = f after T = ThreadPoolExecutor, self.fsdecode
// = f in a method that C.m(os) calls with a module). The closed set of
// what it trusts: shutil.which (os.path, os.environ, os.access, ...),
// shlex.quote and shlex.join, os.path.join (os.fspath), json.dumps
// (JSONEncoder, json.encoder), subprocess.run and its family (Popen),
// ThreadPoolExecutor.submit (its work queue), loggers, and what ssh
// libraries send.
var pyHookAttr = pyNames("which quote join dumps run call check_call check_output Popen getoutput " +
	"getstatusoutput system popen submit getLogger debug info warning warn error exception critical fatal log " +
	"exec_command send_command send_command_timing send_command_expect send_config_set send_config_from_file " +
	// shutil.which
	"path split normcase exists isdir environ confstr defpath fsencode fsdecode pathsep curdir getenv F_OK X_OK " +
	"access _access_check _win_path_needs_curdir _WIN_DEFAULT_PATHEXT " +
	// os.path.join, shlex
	"fspath _get_sep _check_arg_types _find_unsafe " +
	// json.dumps
	"dump JSONEncoder encoder encode iterencode default c_make_encoder _make_iterencode _default_encoder " +
	"encode_basestring encode_basestring_ascii py_encode_basestring py_encode_basestring_ascii " +
	"c_encode_basestring c_encode_basestring_ascii " +
	// subprocess
	"get_exec_path _execute_child _fork_exec _posixsubprocess _USE_POSIX_SPAWN _USE_VFORK " +
	"_args_from_interpreter_flags " +
	// ThreadPoolExecutor.submit
	"ThreadPoolExecutor Executor _work_queue _initializer _initargs _adjust_thread_count _WorkItem")

// pyArgparseParse are the argparse methods that set attributes named by
// strings on the object passed as namespace=.
var pyArgparseParse = pyNames("parse_args parse_known_args parse_intermixed_args parse_known_intermixed_args")

// pyEscBare are builtins that turn resolution off when used by bare name
// (not x.NAME, not def NAME, not NAME = ...): getattr and vars have the
// exceptions pyGetattrLit and pyVarsName.
var pyEscBare = map[string]bool{
	"exec": true, "eval": true, "compile": true, "globals": true, "locals": true, "setattr": true,
	"delattr": true, "breakpoint": true, "execfile": true, "embed": true, "deepcopy": true,
}

// pyDunderOK are the dunder names a file may use (any dunder may be the
// name of a def).
var pyDunderOK = map[string]bool{
	"__name__": true, "__qualname__": true, "__file__": true, "__doc__": true, "__all__": true,
	"__version__": true, "__author__": true, "__slots__": true, "__future__": true, "__debug__": true,
	"__init__": true, "__enter__": true, "__exit__": true, "__aenter__": true, "__aexit__": true,
	"__repr__": true, "__str__": true, "__module__": true, "__post_init__": true,
}

// pySysOK are the attributes of sys a file may use (sys.path, sys.modules,
// the hooks, the frame functions ... turn resolution off).
var pySysOK = map[string]bool{
	"argv": true, "exit": true, "stdin": true, "stdout": true, "stderr": true, "executable": true,
	"platform": true, "version": true, "version_info": true, "maxsize": true, "exc_info": true,
	"getsizeof": true, "flags": true, "byteorder": true, "hexversion": true, "getrecursionlimit": true,
	"setrecursionlimit": true, "getdefaultencoding": true, "getfilesystemencoding": true, "float_info": true,
	"prefix": true, "base_prefix": true, "exec_prefix": true, "implementation": true, "orig_argv": true,
}

// pyYAMLBad are the PyYAML loaders that can build arbitrary objects.
var pyYAMLBad = map[string]bool{
	"load": true, "load_all": true, "unsafe_load": true, "unsafe_load_all": true, "full_load": true,
	"full_load_all": true, "Loader": true, "UnsafeLoader": true, "FullLoader": true, "CLoader": true,
	"CUnsafeLoader": true, "CFullLoader": true, "add_constructor": true, "add_multi_constructor": true,
}

// pyEscStrRE is what a string literal may not hold (a string can become
// code: an annotation get_type_hints evaluates, a name pkgutil resolves,
// text a helper execs).
var pyEscStrRE = regexp.MustCompile(`\b(?:globals|locals|vars|exec|eval|execfile|setattr|delattr|__import__|breakpoint|embed)\s*\(|__dict__|__builtins__|\bbuiltins\b|\bimportlib\b|\brunpy\b|\bsys\s*\.\s*modules\b|\bf_(?:globals|locals|back)\b|\b_getframe\b|\b_current_frames\b|\binspect\s*\.|\bctypes\b|\bgc\s*\.|\b(?:c?[Pp]ickle|marshal|shelve|dill|cloudpickle|jsonpickle|joblib)\b|\byaml\s*\.\s*(?:unsafe_)?load(?:_all)?\s*\(|\b(?:__globals__|__closure__|cell_contents|__code__|__defaults__|__kwdefaults__|__self__|__func__|__class__|__subclasses__|__bases__|__mro__|tb_frame|gi_frame|cr_frame|ag_frame|func_globals|PYTHONINSPECT)\b|\b(?:pdb|ipdb|pudb|bdb|IPython)\b|\bcode\s*\.\s*(?:interact|Interactive\w*)\b`)

// pyImport is an import statement: import MOD [as X] (one per module), or
// from MOD import NAMES.
type pyImport struct {
	mod   string   // dotted; a relative import starts with dots
	names []string // from-import: what it imports ("*" for a star import)
	binds []string // the names it binds in the importing scope
	alias bool     // import MOD as X
	from  bool
}

func (im pyImport) top() string {
	t, _, _ := strings.Cut(im.mod, ".")
	return t
}

// pyImportsOf returns the import statements of a logical line and the
// token spans they take; ok is false when one does not read as an import.
func pyImportsOf(toks []ptok) (out []pyImport, spans [][2]int, ok bool) {
	for k := 0; k < len(toks); k++ {
		if !toks[k].name("import") {
			continue
		}
		s := k
		for s > 0 && !toks[s-1].op(";") && !toks[s-1].op(":") {
			s--
		}
		e := k + 1
		for e < len(toks) && !toks[e].op(";") {
			e++
		}
		from, mod := false, ""
		switch {
		case s == k:
		case toks[s].name("from") && s+1 < k:
			from = true
			for _, t := range toks[s+1 : k] {
				if t.k != ptName && !t.op(".") && !t.op("...") {
					return nil, nil, false
				}
				mod += t.s
			}
		default:
			return nil, nil, false
		}
		body := toks[k+1 : e]
		if from && len(body) >= 2 && body[0].op("(") && body[len(body)-1].op(")") {
			body = body[1 : len(body)-1]
		}
		segs := splitTop(body, ",")
		if len(segs) == 0 {
			return nil, nil, false
		}
		im := pyImport{mod: mod, from: from}
		for _, seg := range segs {
			if len(seg) == 0 {
				continue
			}
			bind := ""
			if n := len(seg); n >= 3 && seg[n-2].name("as") && seg[n-1].isVar() {
				bind, seg = seg[n-1].s, seg[:n-2]
			}
			if from {
				if len(seg) != 1 || !seg[0].isVar() && !seg[0].op("*") {
					return nil, nil, false
				}
				im.names = append(im.names, seg[0].s)
				if bind == "" {
					bind = seg[0].s
				}
				if !seg[0].op("*") {
					im.binds = append(im.binds, bind)
				}
				continue
			}
			dotted := ""
			for j, t := range seg {
				if j%2 == 0 && !t.isVar() || j%2 == 1 && !t.op(".") {
					return nil, nil, false
				}
				dotted += t.s
			}
			if len(seg)%2 == 0 {
				return nil, nil, false
			}
			one := pyImport{mod: dotted, alias: bind != ""}
			if bind == "" {
				bind = seg[0].s
			}
			one.binds = []string{bind}
			out = append(out, one)
		}
		if from {
			out = append(out, im)
		}
		spans = append(spans, [2]int{s, e})
		k = e
	}
	return out, spans, true
}

func isDunder(s string) bool {
	return len(s) > 4 && strings.HasPrefix(s, "__") && strings.HasSuffix(s, "__")
}

// pyIdent reports a plain identifier.
func pyIdent(s string) bool {
	if s == "" || !isIdentStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isIdentChar(s[i]) {
			return false
		}
	}
	return true
}

// pyEscapeImports reports import statements that turn resolution off.
func pyEscapeImports(imps []pyImport) bool {
	for _, im := range imps {
		top := im.top()
		if pyEscMod[top] || pyEscImport[top] || im.mod == "logging.config" || strings.HasPrefix(im.mod, "logging.config.") {
			return true
		}
		only := pyModOnly[top]
		if only != nil && im.alias {
			return true // import sys as s: its uses are checked by name
		}
		for _, n := range im.names {
			switch {
			case n == "*":
				return true // names the resolver cannot list
			case only != nil && im.mod == top && !only[n],
				pyEscMod[n] || pyEscAttr[n] || pyEscBare[n] || n == "getattr" || n == "vars",
				isDunder(n) && !pyDunderOK[n],
				strings.HasPrefix(n, "_") && !isDunder(n),
				im.mod == "logging" && n == "config",
				top == "yaml" && pyYAMLBad[n],
				top == "code" && (n == "interact" || strings.HasPrefix(n, "Interactive")):
				return true
			}
		}
	}
	return false
}

// pyEscCtx is what pyEscapeToks knows of the file's imports: imported,
// every name an import binds; modules, the names import M [as X] binds
// to a module object; only, the modules of pyModOnly imported under
// their own name.
type pyEscCtx struct {
	imported, modules, only map[string]bool
}

// pyEscapeHatch reports program text (its logical lines and imports) that
// may read or change its own names in ways the resolver cannot follow.
func pyEscapeHatch(lines []pyLine, imps []pyImport) bool {
	if pyEscapeImports(imps) {
		return true
	}
	ctx := &pyEscCtx{imported: map[string]bool{}, modules: map[string]bool{}, only: map[string]bool{}}
	for _, im := range imps {
		for _, b := range im.binds {
			ctx.imported[b] = true
			if !im.from {
				ctx.modules[b] = true
			}
		}
		if !im.from && !im.alias && pyModOnly[im.top()] != nil {
			ctx.only[im.top()] = true
		}
	}
	for _, ln := range lines {
		_, spans, _ := pyImportsOf(ln.toks)
		toks := ln.toks
		in := func(i int) bool {
			for _, sp := range spans {
				if i >= sp[0] && i < sp[1] {
					return true
				}
			}
			return false
		}
		if pyEscapeToks(toks, in, ctx) {
			return true
		}
	}
	return false
}

// pyEscapeToks checks tokens (skip: the import statements, already
// checked) and the code of their f-string fields.
func pyEscapeToks(toks []ptok, skip func(int) bool, ctx *pyEscCtx) bool {
	for i, t := range toks {
		if skip != nil && skip(i) {
			continue
		}
		prev, next := tokAt(toks, i-1), tokAt(toks, i+1)
		switch t.k {
		case ptStr:
			ps := t.str
			lit := t.s
			if ps.fstr {
				var b strings.Builder
				for _, part := range ps.parts {
					b.WriteString(part.lit)
				}
				lit = b.String()
				for _, c := range ps.codes {
					if pyEscapeToks(c, nil, ctx) {
						return true
					}
				}
			}
			if strings.Contains(lit, "__main__") && !(ps.ok && !ps.fstr && ps.val == "__main__" && pyMainCompare(toks, i)) {
				return true
			}
			if pyEscStrRE.MatchString(lit) {
				return true
			}
			continue
		case ptName:
		default:
			continue
		}
		s := t.s
		if pyKeywords[s] || prev.name("def") || prev.name("class") {
			continue
		}
		if pyEscMod[s] {
			return true
		}
		if isDunder(s) {
			if s == "__class__" && next.op(".") && (tokAt(toks, i+2).name("__name__") || tokAt(toks, i+2).name("__qualname__")) {
				continue
			}
			if !pyDunderOK[s] {
				return true
			}
			continue
		}
		if s == "wraps" && !pyOneArg(toks, i) {
			return true // functools.wraps(f, assigned, updated): setattr by name
		}
		if prev.op(".") {
			if pyEscAttrTok(toks, i, ctx) {
				return true
			}
			continue
		}
		if only := pyModOnly[s]; only != nil && (s == "sys" || ctx.only[s]) {
			if a := tokAt(toks, i+2); next.op(".") && a.k == ptName && only[a.s] {
				continue
			}
			return true // passed, stored, or a name that reaches the interpreter or runs strings
		}
		if next.op("=") {
			continue // an assignment target or a keyword argument's name
		}
		if ctx.modules[s] && !next.op(".") && !pyModTest(toks, i) {
			return true // a module object handed around: what it is given to may change it
		}
		switch {
		case s == "getattr":
			if !pyGetattrLit(toks, i) {
				return true
			}
		case s == "vars":
			if !pyVarsName(toks, i, ctx.imported) {
				return true
			}
		case pyEscBare[s]:
			return true
		}
	}
	return false
}

// pyEscAttrTok reports the attribute toks[i] (x.NAME) turning resolution
// off: a name of pyEscAttr, a private name not of self or cls, a store
// into what an import binds (tarfile.shutil.which = f) or into an
// attribute the resolver relies on, argparse's namespace=.
func pyEscAttrTok(toks []ptok, i int, ctx *pyEscCtx) bool {
	s := toks[i].s
	r := tokAt(toks, i-2)
	bareRecv := !tokAt(toks, i-3).op(".")
	selfRecv := (r.name("self") || r.name("cls")) && bareRecv
	switch {
	case pyEscAttr[s],
		strings.HasPrefix(s, "_") && !pyPrivOK[s] && !selfRecv,
		s == "config" && r.name("logging") && bareRecv,
		(s == "interact" || strings.HasPrefix(s, "Interactive")) && r.name("code") && bareRecv,
		r.name("yaml") && pyYAMLBad[s] && bareRecv:
		return true
	}
	if pyArgparseParse[s] {
		if !tokAt(toks, i+1).op("(") {
			return true // the method taken: it may be called with a namespace
		}
		c := matchClose(toks, i+1)
		args := splitTop(toks[i+2:min(c, len(toks))], ",")
		if len(args) > 1 {
			return true
		}
		for _, a := range args {
			if len(a) > 0 && (a[0].op("*") || a[0].op("**") || len(a) > 1 && a[0].name("namespace") && a[1].op("=")) {
				return true
			}
		}
	}
	if (s == "dumps" || s == "dump") && tokAt(toks, i+1).op("(") && pyKwOrSplat(toks, i+1, "cls") {
		return true // json.dumps(L, cls=E): E's encode gets L
	}
	if !pyAttrStore(toks, i) {
		return false
	}
	root := pyChainRoot(toks, i)
	if root < 0 || pyHookAttr[s] {
		return true // (json.encoder).x = f: what the root is cannot be told
	}
	rn := toks[root].s
	return ctx.imported[rn] && !(rn == "sys" && root == i-2 && (s == "stdout" || s == "stderr" || s == "stdin"))
}

// pyKwOrSplat reports the call whose "(" is toks[o] passing keyword kw or
// a ** splat (which may hold kw).
func pyKwOrSplat(toks []ptok, o int, kw string) bool {
	c := matchClose(toks, o)
	for _, a := range splitTop(toks[o+1:min(c, len(toks))], ",") {
		if len(a) > 0 && (a[0].op("**") || len(a) > 1 && a[0].name(kw) && a[1].op("=")) {
			return true
		}
	}
	return false
}

// pyAttrStore reports the attribute toks[i] (x.NAME) as the target of an
// assignment, an augmented or annotated assignment, a for or as target,
// or del.
func pyAttrStore(toks []ptok, i int) bool {
	next := tokAt(toks, i+1)
	if next.op("=") || next.k == ptOp && pyAugOps[next.s] {
		return true
	}
	root := pyChainRoot(toks, i)
	if root < 0 {
		return false
	}
	before := tokAt(toks, root-1)
	end := next.k == 0 || next.op(",") || next.op(";") || next.op(")") || next.op(":")
	switch {
	case next.op(":") && (root == 0 || before.op(";")):
		return true // a.b: T [= v]
	case before.name("for") && next.name("in"),
		before.name("as") && end,
		before.name("del") && end,
		before.op(",") && end && tokAt(toks, 0).name("del"):
		return true
	}
	return false
}

// pyChainRoot returns the index of the name an attribute chain ending in
// toks[i] starts with (a.b[c].d: a's), -1 when it starts with anything
// else (a literal, a parenthesized expression).
func pyChainRoot(toks []ptok, i int) int {
	j := i
	for tokAt(toks, j-1).op(".") {
		k := j - 2
		for k >= 0 && (toks[k].op(")") || toks[k].op("]")) {
			o := pyMatchOpen(toks, k)
			if o < 0 {
				return -1
			}
			k = o - 1
		}
		if k < 0 || toks[k].k != ptName {
			return -1
		}
		j = k
	}
	return j
}

// pyModTest reports a module name at toks[i] that is only tested (if
// yaml:, yaml is None, not yaml), as after try: import yaml / except
// ImportError: yaml = None.
func pyModTest(toks []ptok, i int) bool {
	prev, next := tokAt(toks, i-1), tokAt(toks, i+1)
	cmp := func(t ptok) bool { return t.name("is") || t.op("==") || t.op("!=") }
	if cmp(next) || cmp(prev) || prev.name("not") {
		return true
	}
	return (prev.k == 0 || prev.name("if") || prev.name("elif") || prev.name("while") || prev.name("and") || prev.name("or")) &&
		(next.k == 0 || next.op(":") || next.name("and") || next.name("or") || next.name("else"))
}

// pyOneArg reports NAME(x) at toks[i]: one positional argument, no
// keyword, no splat.
func pyOneArg(toks []ptok, i int) bool {
	if !tokAt(toks, i+1).op("(") {
		return false
	}
	c := matchClose(toks, i+1)
	if c >= len(toks) {
		return false
	}
	args := splitTop(toks[i+2:c], ",")
	if len(args) != 1 || len(args[0]) == 0 || args[0][0].op("*") || args[0][0].op("**") {
		return false
	}
	return !(len(args[0]) > 1 && args[0][0].k == ptName && args[0][1].op("="))
}

// pyMainCompare reports the string "__main__" at toks[i] compared with
// __name__ (if __name__ == "__main__":).
func pyMainCompare(toks []ptok, i int) bool {
	eq := func(t ptok) bool { return t.op("==") || t.op("!=") }
	if eq(tokAt(toks, i-1)) && tokAt(toks, i-2).name("__name__") && !tokAt(toks, i-3).op(".") {
		return true
	}
	return eq(tokAt(toks, i+1)) && tokAt(toks, i+2).name("__name__") && !tokAt(toks, i+3).op(".") && !tokAt(toks, i+3).op("[")
}

// pyGetattrLit reports getattr(X, "name"[, default]) at toks[i] with a
// literal attribute name that reaches nothing pyEscAttr names: the same
// as X.name.
func pyGetattrLit(toks []ptok, i int) bool {
	if !tokAt(toks, i+1).op("(") {
		return false
	}
	c := matchClose(toks, i+1)
	if c >= len(toks) {
		return false
	}
	args := splitTop(toks[i+2:c], ",")
	if len(args) != 2 && len(args) != 3 || len(args[1]) != 1 || args[1][0].k != ptStr {
		return false
	}
	ps := args[1][0].str
	if !ps.ok || ps.fstr || !pyIdent(ps.val) || ps.val[0] == '_' {
		return false
	}
	n := ps.val
	return !pyEscAttr[n] && !pyEscBare[n] && !pyEscMod[n] && n != "getattr" && n != "vars"
}

// pyVarsName reports vars(NAME) at toks[i] with NAME a plain name the file
// does not bind by import (an object's attribute dict, not vars() of the
// namespace, nor of a module), only read: vars(x).items() / .keys() /
// .values() / .get(...) / .copy(), **vars(x), for k in vars(x), an
// f-string field, or the argument of json.dumps or pprint (of the
// imported modules). NAME may hold a module (m = path, or a parameter),
// so the dict it returns may not be changed or handed elsewhere (print
// or str may be the file's own).
func pyVarsName(toks []ptok, i int, imported map[string]bool) bool {
	a := tokAt(toks, i+2)
	if !tokAt(toks, i+1).op("(") || !a.isVar() || !tokAt(toks, i+3).op(")") || imported[a.s] || a.s == "sys" {
		return false
	}
	before, after := tokAt(toks, i-1), tokAt(toks, i+4)
	switch {
	case after.op(".") && tokAt(toks, i+6).op("("):
		m := tokAt(toks, i+5)
		return m.k == ptName && (m.s == "items" || m.s == "keys" || m.s == "values" || m.s == "get" || m.s == "copy")
	case before.op("**") || before.name("in"):
		return true
	case before.k == 0 && after.k == 0:
		return true // an f-string field
	case (before.op("(") || before.op(",")) && (after.op(")") || after.op(",")):
		o := pyOpenOf(toks, i)
		if o < 0 || !toks[o].op("(") {
			return false
		}
		switch c := calleeName(toks, o); c {
		case ".dumps", ".pprint", ".pformat":
			r := pyRecv(toks, o)
			return (r == "json" || r == "pprint") && imported[r]
		}
	}
	return false
}

// pyOpenOf returns the index of the bracket that encloses toks[i] (-1 at
// the top level).
func pyOpenOf(toks []ptok, i int) int {
	d := 0
	for k := i - 1; k >= 0; k-- {
		if toks[k].k != ptOp {
			continue
		}
		switch toks[k].s {
		case ")", "]", "}":
			d++
		case "(", "[", "{":
			if d == 0 {
				return k
			}
			d--
		}
	}
	return -1
}

// pyCookieRE is a source encoding declaration (PEP 263).
var pyCookieRE = regexp.MustCompile(`^[ \t\f]*#.*?coding[:=][ \t]*([-\w.]+)`)

// pyPlainSource reports program text CPython reads as the lexer does: no
// lone CR (a line break for CPython), no NUL, no BOM, and no encoding
// declaration other than UTF-8 or ASCII on its first two lines (utf-7 or
// unicode_escape decode to other code).
func pyPlainSource(src string) bool {
	if strings.HasPrefix(src, "\xef\xbb\xbf") || strings.IndexByte(src, 0) >= 0 {
		return false
	}
	for i := 0; i < len(src); i++ {
		if src[i] == '\r' && (i+1 >= len(src) || src[i+1] != '\n') {
			return false
		}
	}
	first := strings.SplitN(src, "\n", 3)
	for _, l := range first[:min(2, len(first))] {
		if m := pyCookieRE.FindStringSubmatch(l); m != nil {
			switch strings.ReplaceAll(strings.ToLower(m[1]), "_", "-") {
			case "utf-8", "utf8", "ascii", "us-ascii":
			default:
				return false
			}
		}
	}
	return true
}

// pyLex reads program text into logical lines and import statements; ok
// is false when the resolver cannot read it as CPython does.
func pyLex(src string) (lines []pyLine, imps []pyImport, ok bool) {
	if !pyPlainSource(src) {
		return nil, nil, false
	}
	lx := &pyLexer{src: src}
	if lines, ok = lx.lines(); !ok {
		return nil, nil, false
	}
	for _, ln := range lines {
		im, _, ok := pyImportsOf(ln.toks)
		if !ok {
			return nil, nil, false
		}
		imps = append(imps, im...)
	}
	return lines, imps, true
}
