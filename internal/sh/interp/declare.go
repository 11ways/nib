package interp

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/11ways/nib/internal/sh/expand"
	"mvdan.cc/sh/v3/syntax"
)

// declare runs declare, typeset, local, export, readonly and nameref.
func (r *Runner) declare(cm *syntax.DeclClause) {
	command := cm.Variant.Value
	fail := func(code uint8, format string, args ...any) {
		r.errf(command+": "+format+"\n", args...)
		r.exit.code = code
	}
	local, global, functions, names, print := false, false, false, false, false
	array := "" // -a, -A or -n
	set, unset := map[byte]bool{}, map[byte]bool{}
	switch command {
	case "declare", "typeset":
		// When used in a function, "declare" acts as "local"
		// unless the "-g" option is used.
		local = r.inFunc
	case "local":
		if !r.inFunc {
			fail(1, "can only be used in a function")
			return
		}
		local = true
	case "export":
		set['x'] = true
	case "readonly":
		set['r'] = true
	case "nameref":
		array = "-n"
	}
	var operands []*syntax.Assign
	options := true
	for as := range r.flattenAssigns(cm.Args) {
		word := as.Name.Value
		if options && as.Naked && word == "--" {
			options = false
			continue
		}
		if !options || !as.Naked || len(word) < 2 || word[0] != '-' && word[0] != '+' {
			options = false
			operands = append(operands, as)
			continue
		}
		for _, flag := range []byte(word[1:]) {
			switch {
			case flag == 'n' && command == "export":
				delete(set, 'x')
				unset['x'] = true
			case strings.IndexByte("aAn", flag) >= 0 && word[0] == '-':
				array = "-" + string(flag)
			case strings.IndexByte("xrilu", flag) >= 0 && word[0] == '-':
				set[flag] = true
			case strings.IndexByte("xiluaAn", flag) >= 0 && word[0] == '+':
				unset[flag] = true
			case flag == 'g':
				global = true
			case flag == 'f':
				functions = true
			case flag == 'F':
				functions, names = true, true
			case flag == 'p':
				print = true
			case flag == 't' || flag == 'I':
				// Traces and inherited locals change nothing nothing here can show.
			default:
				fail(2, "%c%c: invalid option", word[0], flag)
				return
			}
		}
	}
	if functions {
		r.declareFunctions(command, operands, names, set['x'], unset['x'])
		return
	}
	if len(operands) == 0 {
		for name, vr := range r.variables() {
			if array == "-a" && vr.Kind != expand.Indexed || array == "-A" && vr.Kind != expand.Associative || array == "-n" && vr.Kind != expand.NameRef ||
				set['x'] && !vr.Exported || set['r'] && !vr.ReadOnly || set['i'] && !vr.Integer || local && command == "local" && !vr.Local {
				continue
			}
			r.printVariable(name, vr)
		}
		return
	}
	for _, as := range operands {
		name := as.Name.Value
		if !syntax.ValidName(name) {
			fail(1, "`%s': not a valid identifier", name)
			continue
		}
		vr := r.lookupVar(name)
		if print {
			if !vr.Declared() {
				fail(1, "%s: not found", name)
				continue
			}
			r.printVariable(name, vr)
			continue
		}
		if local && !global && !r.writeEnv.(*overlayEnviron).holds(name) {
			// A local variable begins unset, whatever its name holds outside the function.
			vr = expand.Variable{Exported: vr.Exported}
		}
		for flag := range set {
			switch flag {
			case 'x':
				vr.Exported = true
			case 'i':
				vr.Integer = true
			case 'l':
				vr.Lower, vr.Upper = true, false
			case 'u':
				vr.Upper, vr.Lower = true, false
			}
		}
		for flag := range unset {
			switch flag {
			case 'x':
				vr.Exported = false
			case 'i':
				vr.Integer = false
			case 'l':
				vr.Lower = false
			case 'u':
				vr.Upper = false
			}
		}
		assigned := vr
		switch {
		case !as.Naked:
			if array == "-A" && vr.Kind != expand.Associative && as.Array == nil {
				vr.Kind = expand.Associative
			}
			prev := vr
			name, assigned = r.assignVal(name, vr, as, array)
			if as.Index != nil || as.Array == nil && (prev.Kind == expand.Indexed || prev.Kind == expand.Associative) {
				r.setVarWithIndex(prev, name, as.Index, assigned)
				assigned = r.lookupVar(name)
			}
		case array == "-A" && vr.Kind != expand.Associative:
			assigned.Kind, assigned.Str, assigned.List, assigned.Indexes = expand.Associative, "", nil, nil
		case array == "-a" && vr.Kind == expand.Unknown:
			assigned.Kind = expand.Indexed
		case array == "-n" && vr.Kind == expand.String:
			assigned.Kind = expand.NameRef
		case vr.Set:
			assigned.Kind = expand.KeepValue
		}
		assigned.Local = local && !global
		assigned.ReadOnly = vr.ReadOnly || set['r']
		if vr.ReadOnly && as.Naked {
			assigned.Kind = expand.KeepValue
		}
		if assigned.Kind == expand.Unknown && !assigned.Set {
			// Declared without a value, which setting an unset variable would take away.
			if err := r.writeEnv.(*overlayEnviron).declare(name, assigned); err != nil {
				fail(1, "%s: %v", name, err)
			}
			continue
		}
		r.setVar(name, assigned)
	}
}

// variables are the shell's variables by name, in order.
func (r *Runner) variables() func(func(string, expand.Variable) bool) {
	all := map[string]expand.Variable{}
	for name, vr := range r.writeEnv.Each {
		if vr.Declared() && syntax.ValidName(name) {
			all[name] = vr
		} else {
			delete(all, name)
		}
	}
	return func(yield func(string, expand.Variable) bool) {
		for _, name := range slices.Sorted(maps.Keys(all)) {
			if !yield(name, all[name]) {
				return
			}
		}
	}
}

// printVariable prints a variable as declare -p does, in a form that makes it again.
func (r *Runner) printVariable(name string, vr expand.Variable) {
	flags := vr.Flags()
	if flags == "" {
		flags = "-"
	}
	line := "declare -" + flags + " " + name
	switch {
	case !vr.Set && vr.Str == "" && len(vr.List) == 0 && len(vr.Map) == 0:
	case vr.Kind == expand.Indexed:
		elems := make([]string, len(vr.List))
		for i, value := range vr.List {
			at := i
			if vr.Indexes != nil {
				at = vr.Indexes[i]
			}
			elems[i] = "[" + strconv.Itoa(at) + "]=" + quoteDeclared(value)
		}
		line += "=(" + strings.Join(elems, " ") + ")"
	case vr.Kind == expand.Associative:
		line += "=("
		for _, key := range slices.Sorted(maps.Keys(vr.Map)) {
			shown := key
			if strings.IndexFunc(key, func(r rune) bool { return !syntax.ValidName("a" + string(r)) }) >= 0 {
				shown = quoteDeclared(key)
			}
			line += "[" + shown + "]=" + quoteDeclared(vr.Map[key]) + " "
		}
		line += ")"
	default:
		line += "=" + quoteDeclared(vr.Str)
	}
	r.out(line + "\n")
}

// quoteDeclared quotes a value as declare -p does: in double quotes, or as $'...' when it holds a control character.
func quoteDeclared(value string) string {
	if quoted := expand.QuoteReusable(value); strings.HasPrefix(quoted, "$") {
		return quoted
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(value) + `"`
}

// declareFunctions is declare -f and -F: it prints functions, their names alone for -F, or with -x exports them to the programs the shell
// starts.
func (r *Runner) declareFunctions(command string, operands []*syntax.Assign, names, export, unexport bool) {
	if len(operands) == 0 {
		for _, name := range slices.Sorted(maps.Keys(r.Funcs)) {
			if names {
				r.outf("declare -f %s\n", name)
			} else {
				r.out(r.functionShown(name))
			}
		}
		return
	}
	for _, as := range operands {
		name := as.Name.Value
		switch {
		case r.Funcs[name] == nil:
			if export || unexport {
				r.errf("%s: %s: not a function\n", command, name)
			}
			r.exit.code = 1
		case export:
			exported := maps.Clone(r.exported)
			if exported == nil {
				exported = map[string]bool{}
			}
			exported[name] = true
			r.exported = exported
		case unexport:
			r.exported = maps.Clone(r.exported)
			delete(r.exported, name)
		case names:
			r.outf("%s\n", name)
		default:
			r.out(r.functionShown(name))
		}
	}
}

// functionShown is a function's definition as declare -f and type print it.
func (r *Runner) functionShown(name string) string {
	return name + " () \n" + r.functionText(r.Funcs[name]) + "\n"
}

// holds says whether the scope itself, not one around it, has the variable as a local.
func (o *overlayEnviron) holds(name string) bool {
	vr, ok := o.values[o.normalize(name)]
	return ok && vr.Local
}

// declare gives a variable attributes and no value.
func (o *overlayEnviron) declare(name string, vr expand.Variable) error {
	if o.funcScope && !vr.Local && !o.holds(name) {
		return o.parent.(*overlayEnviron).declare(name, vr)
	}
	if o.Get(name).ReadOnly {
		return errReadOnly
	}
	if o.values == nil {
		o.values = map[string]namedVariable{}
	}
	o.values[o.normalize(name)] = namedVariable{name, vr}
	return nil
}
