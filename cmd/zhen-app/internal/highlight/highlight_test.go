// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package highlight

import (
	"fmt"
	"html"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// ── what comes out ──────────────────────────────────────────────────────

var (
	tag = regexp.MustCompile(`</?[^>]*>`)
	// piece is all the output may be made of: text with no markup character
	// in it, the five escapes, and one span that holds no other.
	piece = regexp.MustCompile(`^(?:(?:[^<>&"']|&(?:lt|gt|amp|#34|#39);)+|<span class="hl-([a-z]+)">(?:[^<>&"']|&(?:lt|gt|amp|#34|#39);)+</span>)`)
)

// check fails unless out is code, escaped, in spans of known classes and
// nothing else.
func check(t *testing.T, info, code, out string) {
	t.Helper()
	for rest := out; rest != ""; {
		m := piece.FindStringSubmatch(rest)
		if m == nil {
			t.Fatalf("%s: %.80q: not text and not a span at %.80q", info, code, rest)
		}
		if m[1] != "" && !slices.Contains(classNames[1:], m[1]) {
			t.Fatalf("%s: %.80q: class hl-%s is not one of the table's", info, code, m[1])
		}
		rest = rest[len(m[0]):]
	}
	if got := html.UnescapeString(tag.ReplaceAllString(out, "")); got != code {
		t.Fatalf("%s: the text changed\n in %.200q\nout %.200q", info, code, got)
	}
	if utf8.ValidString(code) && !utf8.ValidString(out) {
		t.Fatalf("%s: %.80q: a character was cut in two", info, code)
	}
}

func one(t *testing.T, info, code string) string {
	t.Helper()
	out, ok := One(info, code)
	if !ok {
		t.Fatalf("%s: left plain: %.80q", info, code)
	}
	check(t, info, code, out)
	return out
}

// names is one name for each language.
var names = []string{"go", "bash", "console", "yaml", "json", "python", "rust", "c", "sql", "toml", "ini", "nginx", "diff"}

// ── the seven cases of raft/tests/test_zhen_highlight.py ────────────────

func TestLanguagesZhenAnswersUse(t *testing.T) {
	for _, info := range []string{
		"go", "golang", "bash", "sh", "shell", "zsh", "console", "yaml", "yml", "json", "python", "py", "python3",
		"rust", "rs", "c", "h", "sql", "postgresql", "toml", "ini", "systemd", "nginx", "diff", "patch",
		"Go", " go ", "go title=main.go", "BASH\tx",
	} {
		if _, ok := One(info, "x"); !ok {
			t.Errorf("%q is not known", info)
		}
	}
	// Every table is reached by a name, and names above has them all.
	reached := map[*language]bool{}
	for _, l := range byName {
		reached[l] = true
	}
	listed := map[*language]bool{}
	for _, n := range names {
		listed[languageFor(n)] = true
	}
	if len(reached) != len(names) || len(listed) != len(names) {
		t.Errorf("%d languages by name, %d in the test's list of %d", len(reached), len(listed), len(names))
	}
	for ending, l := range byEnding {
		if !reached[l] {
			t.Errorf("%s has a language with no name", ending)
		}
	}
}

func TestFilenameInfoStrings(t *testing.T) {
	for info, want := range map[string]string{
		"file:cmd/x/main.go": "go", "download:runbook.yaml": "yaml", "download: deploy.SH": "bash", "file:a b/c d.py": "python",
		"file:/etc/nginx/nginx.conf": "nginx", "file:unheaded-kanban.service": "ini", "file:x.tar.json": "json", "file:0001.patch": "diff",
		"file:.go": "go",
	} {
		if got := languageFor(info); got == nil || got != languageFor(want) {
			t.Errorf("%q is not %s", info, want)
		}
	}
	for _, info := range []string{
		"file:no-extension-here", "file:", "download:", "file:go", "file:dir.go/README", "file:x.", "file:x.go/", "file:main.go x", "download:python",
	} {
		if languageFor(info) != nil {
			t.Errorf("%q has a language", info)
		}
	}
}

func TestUnknownOrEmptyStaysPlain(t *testing.T) {
	for _, info := range []string{"", "   ", "\n", "not-a-language", "html", "css", "js", "c++", "text", "main.go", ".go", "go,linenos", "g", "\x00", "<script>"} {
		// The code is Go, which nobody is to guess.
		if out, ok := One(info, "package main\n\nfunc main() {}\n"); ok || out != "" {
			t.Errorf("%q: %q, %t", info, out, ok)
		}
	}
}

func TestOutputIsSpansOnlyAndKeepsTheText(t *testing.T) {
	out := one(t, "go", "if a < b && c > \"d\" { return `<script>alert(1)</script>` }\n")
	if !strings.Contains(out, `class="hl-`) || strings.Contains(out, "<script") {
		t.Error(out)
	}
	hostile := `</span></code><script>alert(1)</script><img src=x onerror="alert('1')">&lt;b&gt;&amp;&#34;&#x3c;`
	for _, name := range names {
		for _, form := range []string{
			"%s", "\"%s\"", "'%s'", "`%s`", "# %s", "// %s", "/* %s */", "-- %s", "; %s", "+%s", "$ %s", "key: %s", "key = %s", "[%s]",
			"<<%s", "cat <<EOF\n%s\nEOF\n", "k: |\n  %s\n", "$%s", "${%s}", "#include <%s>", "#[%s]", "@%s", "&%s", "!%s", "1%s", "a%s", "\"\\%s\"", "r#\"%s\"#",
		} {
			one(t, name, fmt.Sprintf(form, hostile))
		}
	}
}

func TestBlankLinesAndLineEndsAreKept(t *testing.T) {
	for _, name := range names {
		for _, code := range []string{
			"", "\n", "\n\nx = 1", "x = 1\n", "x = 1\n\n\n", "  \n\t\n", "a\r\nb\r\n", "\r", "x \t ", "\"a\r\nb\"\r\n", "a: |\r\n  b\r\n\r\nc: d\r\n",
			"\x00\x01\x7f", "\ufeffa", "é \"é\\é\" 'é' é=é #é", "\xff\xfe \"\xc3\" '\xc3' \\\xc3",
		} {
			one(t, name, code)
		}
	}
}

func TestTheLimitsAnswerPlainAndNeverAnError(t *testing.T) {
	full := strings.Repeat("x", MaxBlockBytes)
	if _, ok := One("python", full); !ok {
		t.Error("a block of the largest size is left plain")
	}
	if out, ok := One("python", full+"x"); ok || out != "" {
		t.Error("a block over the size is highlighted")
	}
	// Bytes count, not characters.
	if _, ok := One("python", strings.Repeat("é", MaxBlockBytes/2+1)); ok {
		t.Error("a block over the size in bytes is highlighted")
	}

	small := block{info: "python", code: "x", ok: true}
	if got := shown(highlightBlocks(slices.Repeat([]block{small}, MaxBlocks+2), MaxBlocks+3)); got != strings.Repeat("y", MaxBlocks)+"---" {
		t.Errorf("blocks: %s", got)
	}

	// The total takes every block in, whatever its language.
	big := block{info: "python", code: full, ok: true}
	unknown := block{info: "nothing", code: full, ok: true}
	fits := MaxTotalBytes / MaxBlockBytes
	if got := shown(highlightBlocks(append(slices.Repeat([]block{big}, fits), small), fits+1)); got != strings.Repeat("y", fits)+"-" {
		t.Errorf("total: %s", got)
	}
	if got := shown(highlightBlocks(append(slices.Repeat([]block{unknown}, fits), small), fits+1)); got != strings.Repeat("-", fits+1) {
		t.Errorf("total with an unknown language: %s", got)
	}
	if got := shown(highlightBlocks([]block{small, {info: "python", code: "x"}, small}, 3)); got != "y-y" {
		t.Errorf("a block that is not one: %s", got)
	}
}

// shown is y for each block that has HTML and - for each that has none.
func shown(out []*string) string {
	var b strings.Builder
	for _, s := range out {
		if s == nil {
			b.WriteByte('-')
		} else {
			b.WriteByte('y')
		}
	}
	return b.String()
}

// ── what each language colours ──────────────────────────────────────────

// marked writes a highlighted block as text: ⟨k:func⟩ for a span.
func marked(out string) string {
	out = strings.ReplaceAll(out, `<span class="hl-`, "⟨")
	out = strings.ReplaceAll(out, `">`, ":")
	return html.UnescapeString(strings.ReplaceAll(out, "</span>", "⟩"))
}

func TestWhatEachLanguageColours(t *testing.T) {
	for _, c := range []struct{ info, code, want string }{
		// Go
		{"go", "// a \"b\"\nfunc main() {", "⟨c:// a \"b\"⟩\n⟨k:func⟩ ⟨nf:main⟩() {"},
		{"go", "func (s *T) Run[K any](n int) error", "⟨k:func⟩ (s *T) Run[K ⟨kt:any⟩](n ⟨kt:int⟩) ⟨kt:error⟩"},
		{"go", "func Map[K any]()", "⟨k:func⟩ ⟨nf:Map⟩[K ⟨kt:any⟩]()"},
		{"go", "type T struct { /* x\n */ A string }", "⟨k:type⟩ ⟨nc:T⟩ ⟨k:struct⟩ { ⟨c:/* x\n */⟩ A ⟨kt:string⟩ }"},
		{"go", "x := \"a\\n\\x41\\\"\" + `b\\n\n` + '\\''", "x := ⟨s:\"a⟩⟨se:\\n\\x41\\\"⟩⟨s:\"⟩ + ⟨s:`b\\n\n`⟩ + ⟨s:'⟩⟨se:\\'⟩⟨s:'⟩"},
		{"go", "a := []int{0x1F, 1_000, 1.5e-3, 0b10, 7, x1}", "a := []⟨kt:int⟩{⟨m:0x1F⟩, ⟨m:1_000⟩, ⟨m:1.5e-3⟩, ⟨m:0b10⟩, ⟨m:7⟩, x1}"},
		{"go", "return nil, len(s), s.len, t.Close()", "⟨k:return⟩ ⟨kc:nil⟩, ⟨nb:len⟩(s), s.len, t.⟨nf:Close⟩()"},
		{"go", "s := \"open\nx := 1", "s := ⟨s:\"open⟩\nx := ⟨m:1⟩"},

		// shell
		{"bash", "#!/bin/sh\nif [ -z \"$A\" ]; then echo hi # no\nfi", "⟨c:#!/bin/sh⟩\n⟨k:if⟩ [ -z ⟨s:\"⟩⟨si:$A⟩⟨s:\"⟩ ]; ⟨k:then⟩ ⟨nb:echo⟩ hi ⟨c:# no⟩\n⟨k:fi⟩"},
		{"bash", "A=1 B+='$x\ny' c-d=2 e#f", "⟨nv:A⟩=⟨m:1⟩ ⟨nv:B⟩+=⟨s:'$x\ny'⟩ c-d=⟨m:2⟩ e#f"},
		{"bash", "x ${A:-b} ${#C} $1 $? $@ $ $(ls)", "x ⟨nv:${A⟩:-b} ⟨nv:${#C}⟩ ⟨nv:$1⟩ ⟨nv:$?⟩ ⟨nv:$@⟩ $ $(ls)"},
		{"bash", "f() { /usr/bin/test --for if-up; }", "⟨nf:f⟩() { /usr/bin/test --for if-up; }"},
		{"bash", "cat <<'EOF' > f\ndon't $x\nEOF\necho", "cat <<⟨s:'EOF'⟩ > f\n⟨s:don't $x\nEOF⟩\n⟨nb:echo⟩"},
		{"bash", "cat <<-A <<B\n1\n\tA\n2\nB\nfi", "cat <<-⟨s:A⟩ <<⟨s:B⟩\n⟨s:1\n\tA⟩\n⟨s:2\nB⟩\n⟨k:fi⟩"},
		{"bash", "cat << EOF\nEOF \nEOFX\nEOF", "cat << ⟨s:EOF⟩\n⟨s:EOF \nEOFX\nEOF⟩"},
		{"bash", "x=$((1 << n))\nfi; y <<< z\nfi", "⟨nv:x⟩=$((⟨m:1⟩ << n))\n⟨k:fi⟩; y <<< z\n⟨k:fi⟩"},
		{"bash", "echo \\\" $'a\\'b' fi", "⟨nb:echo⟩ \\\" ⟨s:$'a⟩⟨se:\\'⟩⟨s:b'⟩ ⟨k:fi⟩"},
		{"bash", "function go_on {", "⟨k:function⟩ ⟨nf:go_on⟩ {"},

		// console
		{"console", "$ echo \"a\nif\n# ls 'x\n[root@h ~]# fi\nu@h:~$ fi\n> fi\nx$ y", "⟨gp:$ ⟩⟨nb:echo⟩ ⟨s:\"a⟩\nif\n⟨gp:# ⟩ls ⟨s:'x⟩\n⟨gp:[root@h ~]# ⟩⟨k:fi⟩\n⟨gp:u@h:~$ ⟩⟨k:fi⟩\n⟨gp:> ⟩⟨k:fi⟩\nx$ y"},

		// YAML
		{"yaml", "# c\nname: it's a \"b\" # c\nn: 3\nok: true\nv: 1.2 x\nu: http://x#y", "⟨c:# c⟩\n⟨nt:name⟩: it's a \"b\" ⟨c:# c⟩\n⟨nt:n⟩: ⟨m:3⟩\n⟨nt:ok⟩: ⟨kc:true⟩\n⟨nt:v⟩: 1.2 x\n⟨nt:u⟩: http://x#y"},
		{"yaml", "- a: 'x: ''y'\n  \"k\": \"\\n\"\n- - -1\n- no way", "- ⟨nt:a⟩: ⟨s:'x: ''y'⟩\n  ⟨nt:\"k\"⟩: ⟨s:\"⟩⟨se:\\n⟩⟨s:\"⟩\n- - ⟨m:-1⟩\n- no way"},
		{"yaml", "run: |-\n  if x: y\n\n  # z\nb: >=1\nc: >\n d", "⟨nt:run⟩: |-\n⟨s:  if x: y\n\n  # z\n⟩⟨nt:b⟩: >=1\n⟨nt:c⟩: >\n⟨s: d⟩"},
		{"yaml", "a: {b: 1, c: [x, no, 'y']}\nd: &e !!str f\ng: *e\n<<: *e", "⟨nt:a⟩: {⟨nt:b⟩: ⟨m:1⟩, ⟨nt:c⟩: [x, ⟨kc:no⟩, ⟨s:'y'⟩]}\n⟨nt:d⟩: ⟨nv:&e⟩ ⟨kt:!!str⟩ f\n⟨nt:g⟩: ⟨nv:*e⟩\n⟨nt:<<⟩: ⟨nv:*e⟩"},
		{"yaml", "a: [\n  b: 1,\n  2\n]\nc: 1\n---\nd: x, e: f", "⟨nt:a⟩: [\n  ⟨nt:b⟩: ⟨m:1⟩,\n  ⟨m:2⟩\n]\n⟨nt:c⟩: ⟨m:1⟩\n---\n⟨nt:d⟩: x, e: f"},

		// JSON
		{"json", `{"a\n" : [1, -2.5e+3, "b:", true, null]}`, `{⟨nt:"a⟩⟨se:\n⟩⟨nt:"⟩ : [⟨m:1⟩, -⟨m:2.5e+3⟩, ⟨s:"b:"⟩, ⟨kc:true⟩, ⟨kc:null⟩]}`},

		// Python
		{"python", "@app.route('/')\ndef f(self):\n    \"\"\"d\n    'x\"\"\"\n    return None", "⟨nd:@app.route⟩(⟨s:'/'⟩)\n⟨k:def⟩ ⟨nf:f⟩(⟨nb:self⟩):\n    ⟨s:\"\"\"d\n    'x\"\"\"⟩\n    ⟨k:return⟩ ⟨kc:None⟩"},
		{"python", "class A(B): x = rb'\\n' + f'\\n' # c\na @ b; os.open()", "⟨k:class⟩ ⟨nc:A⟩(B): x = ⟨s:rb'\\n'⟩ + ⟨s:f'⟩⟨se:\\n⟩⟨s:'⟩ ⟨c:# c⟩\na @ b; os.⟨nf:open⟩()"},

		// Rust
		{"rust", "#[derive(Debug)]\nfn f<'a>(x: &'a str) -> char { 'x' }", "⟨cp:#[derive⟩(Debug)]\n⟨k:fn⟩ ⟨nf:f⟩<⟨nv:'a⟩>(x: &⟨nv:'a⟩ ⟨kt:str⟩) -> ⟨kt:char⟩ { ⟨s:'x'⟩ }"},
		{"rust", "/* a /* b */ c */ println!(\"{}\", r#\"a\"\\n\"#); '\\u{1F}' 1u8 0..5 a!=b", "⟨c:/* a /* b */ c */⟩ ⟨nf:println!⟩(⟨s:\"{}\"⟩, ⟨s:r#\"a\"\\n\"#⟩); ⟨s:'⟩⟨se:\\u{1F}⟩⟨s:'⟩ ⟨m:1u8⟩ ⟨m:0⟩..⟨m:5⟩ a!=b"},
		{"rust", "struct S; r#type; b'a' br\"\\\" 'é'", "⟨k:struct⟩ ⟨nc:S⟩; r#⟨k:type⟩; b⟨s:'a'⟩ ⟨s:br\"\\\"⟩ ⟨s:'é'⟩"},

		// C
		{"c", "#include <stdio.h>\n  # define N 0x10UL\nstruct s { uint8_t a; }; // x", "⟨cp:#include⟩ ⟨s:<stdio.h>⟩\n  ⟨cp:# define⟩ N ⟨m:0x10UL⟩\n⟨k:struct⟩ ⟨nc:s⟩ { ⟨kt:uint8_t⟩ a; }; ⟨c:// x⟩"},
		{"c", "if (a < b) return f('\\0', \"x\\\ny\"); /* o", "⟨k:if⟩ (a < b) ⟨k:return⟩ ⟨nf:f⟩(⟨s:'⟩⟨se:\\0⟩⟨s:'⟩, ⟨s:\"x⟩⟨se:\\\n⟩⟨s:y\"⟩); ⟨c:/* o⟩"},

		// SQL
		{"sql", "SELECT count(*) FROM \"t\" WHERE a = 'it''s\\' AND b > $1 -- c", "⟨k:SELECT⟩ ⟨nb:count⟩(*) ⟨k:FROM⟩ ⟨s:\"t\"⟩ ⟨k:WHERE⟩ a = ⟨s:'it''s\\'⟩ ⟨ow:AND⟩ b > ⟨nv:$1⟩ ⟨c:-- c⟩"},
		{"sql", "create table t.date (id BIGINT default null); /* /* */ x */ $$ begin", "⟨k:create⟩ ⟨k:table⟩ t.date (id ⟨kt:BIGINT⟩ ⟨k:default⟩ ⟨kc:null⟩); ⟨c:/* /* */ x */⟩ $$ ⟨k:begin⟩"},

		// TOML
		{"toml", "[a.b] # c\n[[d]]\nk-1 = true\n\"q\" = \"\\t\"\nx = [\n [1, 2],\n]\ny = {z = 'a\\'}", "⟨k:[a.b]⟩ ⟨c:# c⟩\n⟨k:[[d]]⟩\n⟨na:k-1⟩ = ⟨kc:true⟩\n⟨na:\"q\"⟩ = ⟨s:\"⟩⟨se:\\t⟩⟨s:\"⟩\n⟨na:x⟩ = [\n [⟨m:1⟩, ⟨m:2⟩],\n]\n⟨na:y⟩ = {⟨na:z⟩ = ⟨s:'a\\'⟩}"},

		// INI and systemd
		{"systemd", "[Unit]\nDescription=Zhen's app # 1\n; c\nExecStart=/bin/x --a=1 \\\n  b=2 \"c\" $MAINPID\nRestart=no", "⟨k:[Unit]⟩\n⟨na:Description⟩=Zhen's app # ⟨m:1⟩\n⟨c:; c⟩\n⟨na:ExecStart⟩=/bin/x --a=⟨m:1⟩ \\\n  b=⟨m:2⟩ ⟨s:\"c\"⟩ ⟨nv:$MAINPID⟩\n⟨na:Restart⟩=⟨kc:no⟩"},

		// nginx
		{"nginx", "server { # c\n  listen 443 ssl; gzip on;\n  return 301 https://$host\n    'x';\n}", "⟨k:server⟩ { ⟨c:# c⟩\n  ⟨k:listen⟩ ⟨m:443⟩ ssl; ⟨k:gzip⟩ ⟨kc:on⟩;\n  ⟨k:return⟩ ⟨m:301⟩ https://⟨nv:$host⟩\n    ⟨s:'x'⟩;\n}"},

		// diff
		{"diff", "diff --git a b\nindex 1..2\n--- a\n+++ b\n@@ -1 +1 @@ f\n x\n-y\n+z\n\\ No", "⟨gh:diff --git a b\nindex 1..2\n⟩⟨gd:--- a\n⟩⟨gi:+++ b\n⟩⟨gu:@@ -1 +1 @@ f\n⟩ x\n⟨gd:-y\n⟩⟨gi:+z\n⟩\\ No"},
	} {
		if got := marked(one(t, c.info, c.code)); got != c.want {
			t.Errorf("%s: %q\n got %s\nwant %s", c.info, c.code, got, c.want)
		}
	}
}

func TestWhatIsANumber(t *testing.T) {
	for text, want := range map[string]bool{
		"0": true, "42": true, "1_000": true, "3.14": true, "10.10.20.1": true, "1e5": true, "1e-5": true, "2E+3": true, "0x1f": true, "0XFFul": true,
		"0x1p-2": true, "0b101": true, "0o17": true, "64k": true, "10ms": true, "5MiB": true, "1u8": true, "7usize": true, "2f32": true, "1.5f": true, "0xffu8": true,
		"1561467a4": false, "1f3c9ab": false, "0x": false, "0xzz": false, "3rdparty_name": false, "12é": false, "1e5x9": false, "1a8": false, "12abcdef": false, "0b": false,
	} {
		if end, ok := number(text, 0); ok != want || end != len(text) {
			t.Errorf("%s: %t, %d of %d", text, ok, end, len(text))
		}
	}
}

// ── hostile input ───────────────────────────────────────────────────────

// nasty are the beginnings of things that never end: each one repeated is a
// block in which a scanner that looks ahead for an end, and does not find
// it, would look at everything after it again and again.
var nasty = []string{
	"\"", "'", "`", "\"\"\"", "'''", "\\", "\"\\", "'\\", "\"\n", "'\n", "\"a' ", "'a ", "'a", "r#", "r#\"", "r#\"\"", "br##\"#", "b'", "rb'", "f\"",
	"/*", "/*/", "/**", "*/", "/* */", "//", "--", "#", " #", "\n#", ";", "\n;", "$", "${", "${a", "${#", "$(", "\"${", "\"$a", "$'", "$$", "$a$", "$1",
	"<<", "<<A", "<<A\n", "<<A ", "<<'A", "<<\"A\"", "<<-A\nA\n", "<<A\nB\n", "<< ", "<<<", "<<A<<B\nA\n",
	"[", "\n[", "\n[a", "]", "{", "}", "[]", "{a: ", "{a:", ",", ", ", ":", ": ", "a:", "a: ", "a b", "- ", "-", "\n- ", "\n-", "? ", "\"a\" ", "\"a\":", "\"a\"  ",
	"|", ">", "a: |\n", "a: |\n ", "a: >\n\n", "|\n", "- |\n ", "&", "&a ", "*", "*a", "!", "!a ", "%", "@", "@a.", "\n@a", "\n@", "\n@a.",
	"#[", "#![", "\n#", "\n# ", "\n#include <", "\n#include ", "#include <a", "a!", "a!(", "a(", "a ", "a  ", "a=", "a =", "a   =", "\na", "\na =", "\n a ", "=",
	"\n$ ", "\n# ", "\n[a", "\n[a]# ", "\nu@h:", "\n$ '", "\n> <<A", "1", "1 ", "1.", "1e", "1e-", "0x", "0x1p", "1_", "1a", "..", "1..",
	"func ", "type ", "def ", "class a", "struct\n", "fn\t", " ", "\t", "\n", "\r", "\r\n", "\n ", " \n", "\x00", "é", "'é", "\\é", "\xff", "\xc3", "\"\xc3",
	"<", "&lt;", "<span class=\"hl-k\">", "</span>", "\\u{", "'\\u{1", "\\x", "\"\\u{1", "+", "\n+", "\n-", "\n@@", "\ndiff ", "\n---", "\n+++",
}

func threadCPU() time.Duration {
	const rusageThread = 1
	var u syscall.Rusage
	if err := syscall.Getrusage(rusageThread, &u); err != nil {
		panic(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// TestTimeIsLinear gives every language twice the largest block of every nasty
// beginning. A pass over it takes some milliseconds, some tens with the race
// detector; one that is quadratic takes many seconds. A pass that is slow on
// every try is then judged by how it grows, not by its time alone: a busy
// machine makes every pass slow, and only a quadratic one takes sixteen times
// as long for four times the text. What is counted is the CPU time the pass
// used, not the time others had the processor.
func TestTimeIsLinear(t *testing.T) {
	const size, limit, tries = 2 * MaxBlockBytes, time.Second, 3
	// The CPU time of the pass's own thread, or limit if the pass is still
	// going after so long on the clock.
	took := func(l *language, code string, limit time.Duration) time.Duration {
		done := make(chan time.Duration, 1)
		go func() {
			runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
			start := threadCPU()
			l.highlight(code)
			done <- threadCPU() - start
		}()
		select {
		case d := <-done:
			return d
		case <-time.After(20 * limit):
			return 20 * limit
		}
	}
	best := func(l *language, code string, limit time.Duration) time.Duration {
		d := took(l, code, limit)
		for i := 1; i < tries && d >= limit; i++ {
			d = min(d, took(l, code, limit))
		}
		return d
	}
	for _, name := range names {
		l, before := languageFor(name), ""
		if name == "console" {
			before = "$ " // or it is all output, which is not looked at
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, n := range nasty {
				block := func(size int) string {
					code := strings.Repeat(n, size/len(n)+1)
					return before + code[:size/2] + strings.Repeat("a", 64) + code[:size/2]
				}
				if best(l, block(size), limit) < limit {
					continue
				}
				const patience = 5 * time.Second
				whole := best(l, block(size), patience)
				quarter := best(l, block(size/4), patience)
				if whole >= patience || whole > 9*quarter {
					t.Fatalf("%q: %s for %d bytes and %s for a quarter of them: it does not grow in step", n, whole, size, quarter)
				}
				t.Logf("%q: %s for %d bytes, %s for a quarter: slow and in step, a busy machine", n, whole, size, quarter)
			}
		})
	}
}

// TestTheAnswerIsBounded: a class change at every character is the worst.
func TestTheAnswerIsBounded(t *testing.T) {
	for _, name := range names {
		for _, n := range nasty {
			code := strings.Repeat(n, 2048/len(n))
			if out := one(t, name, code); len(out) > 32*len(code) {
				t.Errorf("%s: %q: %d bytes from %d", name, n, len(out), len(code))
			}
		}
	}
}

func FuzzHighlight(f *testing.F) {
	for i, n := range nasty {
		f.Add(names[i%len(names)], n+"a "+n+"\n"+n)
	}
	for _, name := range names {
		f.Add(name, "a: |\n  x\nfunc f() { \"\\u{1F}${a}\" /* 'x' */ } # c\n[s]\nk = 1 <<A\nb\nA\n")
	}
	f.Add("file:x.go", "x")
	f.Add("", "x")
	f.Fuzz(func(t *testing.T, info, code string) {
		if out, ok := One(info, code); ok {
			check(t, info, code, out)
		} else if out != "" {
			t.Fatalf("%q: refused and %q", info, out)
		}
		// Whatever the name, every table sees the text.
		if len(code) <= MaxBlockBytes {
			for _, name := range names {
				check(t, name, code, languageFor(name).highlight(code))
			}
		}
	})
}
