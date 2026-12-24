// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package highlight

import "strings"

// byName is every language name a fence may carry, in lower case.
var byName = map[string]*language{
	"go": golang, "golang": golang,
	"bash": shell, "sh": shell, "shell": shell, "zsh": shell, "ksh": shell,
	"console": console, "shell-session": console,
	"yaml": yaml, "yml": yaml,
	"json":   jsonData,
	"python": python, "py": python, "python3": python, "py3": python,
	"rust": rust, "rs": rust,
	"c": clang, "h": clang,
	"sql": sql, "postgresql": sql, "postgres": sql, "plpgsql": sql,
	"toml": toml,
	"ini":  ini, "cfg": ini, "dosini": ini, "systemd": ini,
	"nginx": nginx,
	"diff":  diff, "udiff": diff, "patch": diff,
}

// byEnding is every file ending "file:" and "download:" go by. nginx.conf is
// known by its whole name.
var byEnding = map[string]*language{
	".go": golang, ".sh": shell, ".bash": shell, ".zsh": shell, ".ksh": shell, ".yaml": yaml, ".yml": yaml, ".json": jsonData,
	".py": python, ".rs": rust, ".c": clang, ".h": clang, ".sql": sql, ".toml": toml, ".ini": ini, ".cfg": ini,
	".service": ini, ".socket": ini, ".timer": ini, ".target": ini, ".mount": ini, ".path": ini, ".slice": ini,
	".diff": diff, ".patch": diff,
}

// shellMarks are the characters that name a shell variable alone.
const shellMarks = "?!#@*$-"

var (
	yaml    = &language{lines: yamlLines}
	diff    = &language{lines: diffLines}
	console = &language{lines: consoleLines}
)

var golang = &language{
	comments: []lineComment{{open: "//"}}, blockOpen: "/*", blockShut: "*/",
	quotes: []quote{{open: `"`, shut: `"`, escapes: true}, {open: `'`, shut: `'`, escapes: true}, {open: "`", shut: "`", multiline: true}},
	words: words(map[class]string{
		keyword: `break case chan const continue default defer else fallthrough for func go goto if import interface map
			package range return select struct switch type var`,
		typeName: `any bool byte comparable complex64 complex128 error float32 float64 int int8 int16 int32 int64 rune string
			uint uint8 uint16 uint32 uint64 uintptr`,
		constant: `true false nil iota`,
		builtin:  `append cap clear close complex copy delete imag len make max min new panic print println real recover`,
	}),
	defines: map[string]class{"func": function, "type": className},
	calls:   true,
}

var shell = &language{
	comments: []lineComment{{open: "#", where: afterSpace}},
	quotes: []quote{
		{open: `$'`, shut: `'`, escapes: true, multiline: true}, {open: `'`, shut: `'`, multiline: true},
		{open: `"`, shut: `"`, escapes: true, multiline: true, vars: true},
	},
	words: words(map[class]string{
		keyword: `if then elif else fi for while until do done case esac in select function time`,
		builtin: `alias bg bind break builtin caller cd command continue declare dirs disown echo enable eval exec exit export
			false fg getopts hash help history jobs kill let local logout popd printf pushd pwd read readonly return set
			shift shopt source test times trap true type typeset ulimit umask unalias unset wait`,
	}),
	starts: "-./~+", holds: "-./:@%~",
	defines: map[string]class{"function": function},
	calls:   true,
	key:     keyRule{mark: '=', class: variable, where: touching},
	vars:    true, varMarks: shellMarks,
	backslash: true,
	special:   shellSpecial,
}

var yamlWords = words(map[class]string{constant: `true false null yes no on off True False Null Yes No On Off TRUE FALSE NULL YES NO ON OFF ~`})

var jsonData = &language{
	quotes: []quote{{open: `"`, shut: `"`, escapes: true}},
	words:  words(map[class]string{constant: `true false null`}),
	key:    keyRule{mark: ':', class: tagName},
}

var python = &language{
	comments: []lineComment{{open: "#"}},
	quotes: []quote{
		{open: `"""`, shut: `"""`, escapes: true, multiline: true}, {open: `'''`, shut: `'''`, escapes: true, multiline: true},
		{open: `"`, shut: `"`, escapes: true}, {open: `'`, shut: `'`, escapes: true},
	},
	prefixes: set(`r u b f br rb fr rf R U B F BR Br bR RB Rb rB FR Fr fR RF Rf rF`),
	words: words(map[class]string{
		keyword: `as assert async await break class continue def del elif else except finally for from global if import lambda
			nonlocal pass raise return try while with yield`,
		constant: `True False None Ellipsis NotImplemented`,
		wordOp:   `and in is not or`,
		builtin: `abs all any bool bytearray bytes callable chr classmethod cls dict dir enumerate eval exec filter float format
			frozenset getattr globals hasattr hash hex id input int isinstance issubclass iter len list locals map max
			memoryview min next object oct open ord pow print property range repr reversed round self set setattr slice sorted
			staticmethod str sum super tuple type vars zip`,
	}),
	defines: map[string]class{"def": function, "class": className},
	calls:   true,
	special: pythonSpecial,
}

var rust = &language{
	comments: []lineComment{{open: "//"}}, blockOpen: "/*", blockShut: "*/", nested: true,
	quotes:   []quote{{open: `"`, shut: `"`, escapes: true, multiline: true}},
	prefixes: set(`r b c br cr`), rawHashes: true,
	words: words(map[class]string{
		keyword: `as async await break const continue crate dyn else enum extern fn for if impl in let loop match mod move mut
			pub ref return self static struct super trait type union unsafe use where while`,
		typeName: `bool char f32 f64 i8 i16 i32 i64 i128 isize str u8 u16 u32 u64 u128 usize Self Box Option Result String Vec`,
		constant: `true false None`,
		builtin:  `Some Ok Err drop`,
	}),
	defines: map[string]class{"fn": function, "struct": className, "enum": className, "trait": className, "union": className, "type": className},
	calls:   true, macros: true,
	special: rustSpecial,
}

var clang = &language{
	comments: []lineComment{{open: "//"}}, blockOpen: "/*", blockShut: "*/",
	quotes: []quote{{open: `"`, shut: `"`, escapes: true}, {open: `'`, shut: `'`, escapes: true}},
	words: words(map[class]string{
		keyword: `auto break case const continue default do else enum extern for goto if inline register restrict return sizeof
			static struct switch typedef union volatile while _Alignas _Alignof _Atomic _Generic _Noreturn _Static_assert
			_Thread_local`,
		typeName: `bool char double float int long short signed unsigned void _Bool size_t ssize_t ptrdiff_t intptr_t uintptr_t
			int8_t int16_t int32_t int64_t uint8_t uint16_t uint32_t uint64_t __u8 __u16 __u32 __u64 __s8 __s16 __s32 __s64
			__be16 __be32 __be64 off_t pid_t time_t FILE`,
		constant: `NULL true false`,
	}),
	defines: map[string]class{"struct": className, "enum": className, "union": className},
	calls:   true,
	special: cSpecial,
}

var sql = &language{
	comments: []lineComment{{open: "--"}}, blockOpen: "/*", blockShut: "*/", nested: true,
	quotes: []quote{{open: `'`, shut: `'`, multiline: true}, {open: `"`, shut: `"`}},
	words: words(map[class]string{
		keyword: `add after all alter always analyze as asc authorization begin before by cascade case check cluster column comment commit
			concurrently conflict constraint create cross cube current cursor database deallocate declare default deferrable
			deferred delete desc distinct do domain drop each else elsif end exception execute explain extension fetch filter
			first following for foreign from full function generated grant group grouping having identity if immutable index inherit inner insert
			instead intersect into join key language last lateral left level limit local lock loop match materialized natural
			next no nothing notify nowait of offset on only option order outer over owner partition perform policy preceding
			prepare primary privileges procedure publication raise recursive references refresh reindex release rename replace
			reset restrict return returning returns revoke right role rollback row rows savepoint schema security select
			sequence session set show stable strict subscription table tablespace temporary temp then to transaction trigger
			truncate type unbounded union unique update usage user using vacuum values view volatile when where while window
			with work except`,
		typeName: `bigint bigserial bit boolean bool bytea char character cidr date decimal double float inet int int2 int4 int8
			integer interval json jsonb macaddr money numeric oid precision real serial smallint smallserial text time
			timestamp timestamptz timetz tsquery tsvector uuid varchar varying vector xml`,
		constant: `true false null`,
		wordOp:   `and or not in is like ilike between exists any some similar`,
		builtin: `abs age array_agg avg cast coalesce concat count current_date current_timestamp current_user date_trunc
			dense_rank extract first_value format gen_random_uuid greatest jsonb_agg jsonb_build_object lag last_value lead
			least length lower max min now nullif pg_size_pretty pg_sleep position rank regexp_replace round row_number
			string_agg substring sum to_char to_timestamp to_tsquery to_tsvector trim unnest upper`,
	}),
	anyCase: true,
	vars:    true,
}

var toml = &language{
	comments: []lineComment{{open: "#"}},
	quotes: []quote{
		{open: `"""`, shut: `"""`, escapes: true, multiline: true}, {open: `'''`, shut: `'''`, multiline: true},
		{open: `"`, shut: `"`, escapes: true}, {open: `'`, shut: `'`},
	},
	words:  words(map[class]string{constant: `true false inf nan`}),
	holds:  "-.",
	key:    keyRule{mark: '=', class: attribute},
	header: true,
}

var ini = &language{
	comments: []lineComment{{open: "#", where: lineStart}, {open: ";", where: lineStart}},
	quotes:   []quote{{open: `"`, shut: `"`, escapes: true}, {open: `'`, shut: `'`, escapes: true}}, quoteAfter: " \t=,:",
	words:   words(map[class]string{constant: `true false yes no on off`}),
	anyCase: true,
	starts:  "-./", holds: "-./:@%",
	key:    keyRule{mark: '=', class: attribute, where: lineStart},
	header: true,
	vars:   true,
}

var nginx = &language{
	comments: []lineComment{{open: "#", where: afterSpace}},
	quotes:   []quote{{open: `"`, shut: `"`, escapes: true, multiline: true, vars: true}, {open: `'`, shut: `'`, escapes: true, multiline: true, vars: true}},
	words:    words(map[class]string{constant: `on off`}),
	starts:   "-./~^", holds: "-./:*",
	directives: true,
	vars:       true,
	backslash:  true,
}

func set(list string) map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq(list) {
		out[w] = true
	}
	return out
}

func words(lists map[class]string) map[string]class {
	out := map[string]class{}
	for c, list := range lists {
		for w := range strings.FieldsSeq(list) {
			out[w] = c
		}
	}
	return out
}
