package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// The raw structs only fix the set of keys, so that strict mode can report
// unknown ones. Values stay untyped: a nil field means the key is absent, and
// type mismatches are reported by the validator alongside every other
// problem instead of aborting the decode at the first one.
type rawFile struct {
	Daemon  *rawDaemon             `toml:"daemon"`
	Timer   map[string]*rawTimer   `toml:"timer"`
	Service map[string]*rawService `toml:"service"`
}

type rawDaemon struct {
	Shell          any `toml:"shell"`
	Interactive    any `toml:"interactive"`
	LogMaxMB       any `toml:"log_max_mb"`
	LogKeep        any `toml:"log_keep"`
	CatchupDelay   any `toml:"catchup_delay"`
	CatchupStagger any `toml:"catchup_stagger"`
}

type rawUnit struct {
	Description any `toml:"description"`
	Command     any `toml:"command"`
	WorkingDir  any `toml:"working_dir"`
	Env         any `toml:"env"`
	Enabled     any `toml:"enabled"`
	Interactive any `toml:"interactive"`
	StopTimeout any `toml:"stop_timeout"`
}

type rawTimer struct {
	rawUnit
	Cron        any `toml:"cron"`
	Every       any `toml:"every"`
	Timezone    any `toml:"timezone"`
	Persistent  any `toml:"persistent"`
	RandomDelay any `toml:"random_delay"`
	Timeout     any `toml:"timeout"`
}

type rawService struct {
	rawUnit
	Restart         any `toml:"restart"`
	RestartDelay    any `toml:"restart_delay"`
	RestartMaxDelay any `toml:"restart_max_delay"`
}

var (
	topKeys     = tomlKeys(reflect.TypeFor[rawFile]())
	daemonKeys  = tomlKeys(reflect.TypeFor[rawDaemon]())
	timerKeys   = tomlKeys(reflect.TypeFor[rawTimer]())
	serviceKeys = tomlKeys(reflect.TypeFor[rawService]())
)

// tomlKeys lists the toml tags of t, flattening embedded structs.
func tomlKeys(t reflect.Type) []string {
	var keys []string
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous {
			keys = append(keys, tomlKeys(f.Type)...)
			continue
		}
		keys = append(keys, f.Tag.Get("toml"))
	}
	return keys
}

// decode parses data into a rawFile. Unknown keys come back as problems; a
// syntax error, or a structural error that leaves nothing to validate, comes
// back as an *Error holding that single problem.
func decode(data []byte, path string) (*rawFile, []Problem, error) {
	var raw rawFile
	dec := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	err := dec.Decode(&raw)
	if err == nil {
		return &raw, caseProblems(data), nil
	}

	var strictErr *toml.StrictMissingError
	if errors.As(err, &strictErr) {
		problems := make([]Problem, 0, len(strictErr.Errors))
		for _, de := range strictErr.Errors {
			line, col := de.Position()
			problems = append(problems, Problem{
				File: path, Line: line, Column: col,
				Message: unknownKeyMessage(de.Key()),
			})
		}
		slices.SortStableFunc(problems, func(a, b Problem) int {
			return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
		})
		return &raw, append(problems, caseProblems(data)...), nil
	}

	var decErr *toml.DecodeError
	if errors.As(err, &decErr) {
		line, col := decErr.Position()
		return nil, nil, &Error{Problems: []Problem{{File: path, Line: line, Column: col, Message: shapeMessage(decErr)}}}
	}
	return nil, nil, &Error{Problems: []Problem{{File: path, Message: shapeMessage(err)}}}
}

// caseProblems reports keys that differ from a valid key only in case. The
// decoder falls back to case-insensitive field matching, so strict mode lets
// "Command" through as command; the config format is case-sensitive.
// These problems carry a field path but no position, because the generic
// decode used to see the keys as written does not keep positions.
func caseProblems(data []byte) []Problem {
	var doc map[string]any
	if toml.Unmarshal(data, &doc) != nil {
		return nil
	}
	var problems []Problem
	check := func(field string, table any, valid []string) {
		m, _ := table.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if slices.Contains(valid, k) {
				continue
			}
			for _, v := range valid {
				if strings.EqualFold(k, v) {
					problems = append(problems, Problem{Field: field, Message: fmt.Sprintf("unknown key %q (did you mean %q?)", k, v)})
					break
				}
			}
		}
	}
	check("top level", doc, topKeys)
	for _, top := range slices.Sorted(maps.Keys(doc)) {
		switch strings.ToLower(top) {
		case "daemon":
			check(top, doc[top], daemonKeys)
		case "timer", "service":
			valid := timerKeys
			if strings.EqualFold(top, "service") {
				valid = serviceKeys
			}
			units, _ := doc[top].(map[string]any)
			for _, name := range slices.Sorted(maps.Keys(units)) {
				check(top+"."+name, units[name], valid)
			}
		}
	}
	return problems
}

// unknownKeyMessage names the first unknown part of key, so that a misspelt
// table such as [timers.backup] is reported as "timers" rather than as the
// first key inside it.
func unknownKeyMessage(key toml.Key) string {
	if len(key) == 0 {
		return "unknown key"
	}
	idx, valid := 0, topKeys
	switch {
	case !slices.Contains(topKeys, key[0]):
	case key[0] == "daemon":
		idx, valid = 1, daemonKeys
	case key[0] == "timer":
		idx, valid = 2, timerKeys
	case key[0] == "service":
		idx, valid = 2, serviceKeys
	}
	if idx >= len(key) {
		idx, valid = len(key)-1, nil
	}
	name, table := key[idx], key[:idx]

	where := "at the top level"
	if len(table) > 0 {
		where = "in [" + strings.Join(table, ".") + "]"
	}
	msg := fmt.Sprintf("unknown key %q %s", name, where)
	if s := suggest(name, valid); s != "" {
		msg += fmt.Sprintf(" (did you mean %q?)", s)
	}
	return msg
}

// shapeMessage rewords go-toml's errors for values the raw structs cannot
// hold, such as "timer = 1" or a [[timer]] array, which otherwise name Go
// types. Leaf values never cause these because they decode into any.
func shapeMessage(err error) string {
	msg := strings.TrimPrefix(err.Error(), "toml: ")
	switch {
	case strings.Contains(msg, "rawTimer"), strings.Contains(msg, "rawFile.Timer"):
		return "timers must be tables named [timer.NAME]"
	case strings.Contains(msg, "rawService"), strings.Contains(msg, "rawFile.Service"):
		return "services must be tables named [service.NAME]"
	case strings.Contains(msg, "rawDaemon"):
		return "daemon must be a table, [daemon]"
	case strings.Contains(msg, "array table"):
		return "units must be tables named [timer.NAME] or [service.NAME], not [[arrays]]"
	}
	return msg
}
