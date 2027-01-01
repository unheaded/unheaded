// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// as is who may write what when one account is the warden's and root's.
func as(uid uint32) []ownedSeries {
	return ownedSeriesOf(&Config{TextfileWardenUID: uid, TextfilePlannedStopUID: uid})
}

func TestTextfileLine(t *testing.T) {
	for in, want := range map[string]string{
		"unheaded_well_backup_last_success_timestamp_seconds 1792078339": `unheaded_well_backup_last_success_timestamp_seconds{host="west"} 1792078339`,
		`x_total{db="a,b",k="v"} 3`:                                      `x_total{host="west",db="a,b",k="v"} 3`,
		`x{a="1",host="west"} 1.5e3`:                                     `x{a="1",host="west"} 1.5e3`,
		`x{} NaN`:                                                        `x{host="west"} NaN`,
		"# HELP x Some help.":                                            "# HELP x Some help.",
		"# TYPE x gauge":                                                 "# TYPE x gauge",
		`esc{msg="a \"quoted\", comma"} -2`:                              `esc{host="west",msg="a \"quoted\", comma"} -2`,
	} {
		got, ok := textfileLine(in, "west")
		if !ok || got != want {
			t.Errorf("%q -> %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{
		"rm -rf /",
		"x 1 2",
		`x{a=b} 1`,
		"x{a=\"1\"}} 1",
		"# random comment",
		"9x 1",
		"x value",
		`x{host="east"} 1`,
		`x{host=""} 1`,
		`x{host="west",host="east"} 1`,
		`unheaded_planned_stop_until_timestamp_seconds{scope="all", host="east"} 1`,
		`x{a="1"} 1 # trailing`,
	} {
		if got, ok := textfileLine(bad, "west"); ok {
			t.Errorf("accepted %q as %q", bad, got)
		}
	}
}

func TestCollectTextfiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("well_backup.prom", "# TYPE a gauge\na 1\nnot a metric\n")
	write(".well_backup.prom.tmp", "half 1\n")
	write("notes.txt", "b 2\n")
	if err := os.Mkdir(filepath.Join(dir, "sub.prom"), 0o700); err != nil {
		t.Fatal(err)
	}
	files, ok := collectTextfiles(dir, "west", as(uint32(os.Getuid())))
	if !ok || len(files) != 2 || files[0].Name != "sub.prom" || files[0].Rejected != 1 || len(files[0].Lines) != 0 {
		t.Fatalf("a directory where a file is expected is counted: got %+v, %v", files, ok)
	}
	if files = files[1:]; files[0].Name != "well_backup.prom" || files[0].Rejected != 1 || len(files[0].Lines) != 2 {
		t.Fatalf("got %+v, %v", files, ok)
	}
	out := promTextTextfiles("west", files, ok)
	for _, want := range []string{
		"huginn_textfile_ok{host=\"west\"} 1\n",
		"a{host=\"west\"} 1\n",
		"huginn_textfile_rejected_lines{host=\"west\",file=\"well_backup.prom\"} 1\n",
		"huginn_textfile_mtime_seconds{host=\"west\",file=\"well_backup.prom\"} ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "half") || strings.Contains(out, "b{") {
		t.Errorf("read a temp or non-.prom file:\n%s", out)
	}
	if _, ok := collectTextfiles(filepath.Join(dir, "missing"), "west", as(0)); ok {
		t.Error("missing directory reported ok")
	}
}

// Every writer of the textfile directory can put a line under any name into
// a file of its own. What the warden says of a host (ADR-116) is taken from
// the warden's own account's files only: a line "nothing is missing" from
// anybody else is dropped and counted.
func TestWardenSeriesOnlyFromTheWardensOwnFile(t *testing.T) {
	dir := t.TempDir()
	body := "# HELP unheaded_expectation_missing x\n# TYPE unheaded_expectation_missing gauge\n" +
		"unheaded_expectation_missing{signal=\"west/unit/x\",kind=\"unit\"} 0\n" +
		"unheaded_warden_last_cycle_timestamp_seconds 1798000000\n" +
		"unheaded_warden_signals{state=\"missing\"} 0\n" +
		"unheaded_wardenish_total 1\nother_metric 2\n"
	for _, name := range []string{"warden.prom", "forged.prom"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	me := uint32(os.Getuid())
	// The files are this test's own: as the warden's account, all of it passes.
	files, ok := collectTextfiles(dir, "west", as(me))
	if !ok || len(files) != 2 || files[0].Rejected != 0 || len(files[0].Lines) != 7 {
		t.Fatalf("the warden's own files: %+v", files)
	}
	// As anybody else's, the warden's series are dropped, line and comment,
	// and the rest of the file stands.
	files, ok = collectTextfiles(dir, "west", as(me+1))
	if !ok || len(files) != 2 {
		t.Fatalf("%+v, %v", files, ok)
	}
	for _, f := range files {
		if f.Rejected != 5 || len(f.Lines) != 2 {
			t.Errorf("%s: %d rejected, lines %q; want the five lines of the warden's series dropped", f.Name, f.Rejected, f.Lines)
		}
		for _, l := range f.Lines {
			if strings.Contains(l, "unheaded_expectation_") || strings.Contains(l, "unheaded_warden_") {
				t.Errorf("%s: a line of the warden's series was forwarded from a file that is not the warden's: %s", f.Name, l)
			}
		}
	}
	out := promTextTextfiles("west", files, true)
	if !strings.Contains(out, "unheaded_wardenish_total{host=\"west\"} 1") || !strings.Contains(out, "huginn_textfile_rejected_lines{host=\"west\",file=\"forged.prom\"} 5") {
		t.Errorf("what is forwarded:\n%s", out)
	}
}

// A planned stop excuses a stopped container and a burnt SLO, so any account
// that writes the directory could silence both. Its marks are root's file's
// alone, and no file marks another host's.
func TestPlannedStopOnlyFromRootsFileAndForThisHost(t *testing.T) {
	const mark = "# HELP unheaded_planned_stop_until_timestamp_seconds x\n# TYPE unheaded_planned_stop_until_timestamp_seconds gauge\n" +
		"unheaded_planned_stop_until_timestamp_seconds{scope=\"all\"} 1798000000\n"
	const foreign = "unheaded_planned_stop_until_timestamp_seconds{scope=\"all\",host=\"east\"} 1798000000\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "planned_stop.prom"), []byte(mark+foreign+"other 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	me := uint32(os.Getuid())
	for _, tc := range []struct {
		name            string
		root, warden    uint32
		lines, rejected int
	}{
		{"root's file: its marks pass, but for the other host's", me, me + 1, 4, 1},
		{"another account's: none passes", me + 1, me + 2, 1, 4},
		{"the warden's account is not root", me + 1, me, 1, 4},
	} {
		files, _ := collectTextfiles(dir, "west", ownedSeriesOf(&Config{TextfileWardenUID: tc.warden, TextfilePlannedStopUID: tc.root}))
		if len(files) != 1 || len(files[0].Lines) != tc.lines || files[0].Rejected != tc.rejected {
			t.Errorf("%s: %+v", tc.name, files)
		}
		if out := promTextTextfiles("west", files, true); strings.Contains(out, "host=\"east\"") {
			t.Errorf("%s: a mark for the other host was forwarded:\n%s", tc.name, out)
		}
	}
	if cfg := defaultConfig(); cfg.TextfilePlannedStopUID != 0 {
		t.Errorf("by default a mark is believed of uid %d, want root", cfg.TextfilePlannedStopUID)
	}
}

// What is no regular file is not read, does not hold the push, and is said:
// a pipe under a collector's name would otherwise hide that its file is gone.
func TestTextfileThatIsNoFileIsCounted(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "host_state.prom"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/proc/version", filepath.Join(dir, "link.prom")); err != nil {
		t.Fatal(err)
	}
	files, ok := collectTextfiles(dir, "west", as(0))
	if !ok || len(files) != 2 || files[0].Rejected != 1 || files[1].Rejected != 1 || len(files[0].Lines)+len(files[1].Lines) != 0 {
		t.Errorf("got %+v, %v; want each with one line rejected", files, ok)
	}
}

// The cut at the cap fell inside a number, and the front half of it was
// forwarded as the reading.
func TestTextfileOverTheCapIsCutAtALine(t *testing.T) {
	dir := t.TempDir()
	last := "last_success_timestamp_seconds 1792078339\n"
	pad := "# HELP x " + strings.Repeat("y", textfileMaxBytes-len("# HELP x \n")-len(last)+5) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "a.prom"), []byte(pad+last), 0o600); err != nil {
		t.Fatal(err)
	}
	files, _ := collectTextfiles(dir, "west", as(0))
	if len(files) != 1 || files[0].Rejected != 1 || len(files[0].Lines) != 1 {
		t.Fatalf("%d files; rejected %d, %d lines, the last %.60q", len(files), files[0].Rejected, len(files[0].Lines), files[0].Lines[len(files[0].Lines)-1])
	}
}

// A file huginn may not read vanished from the page without a sign.
func TestTextfileThatCannotBeReadIsCounted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.prom"), []byte("a 1\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	files, ok := collectTextfiles(dir, "west", as(0))
	if !ok || len(files) != 1 || files[0].Rejected != 1 {
		t.Errorf("got %+v, %v; want the file with one line rejected", files, ok)
	}
}

// A series can be named by a label too, and by that name anybody could write
// the warden's.
func TestTextfileLineWithASecondName(t *testing.T) {
	for _, l := range []string{`x{__name__="unheaded_warden_signals",state="missing"} 0`, `x{a="1", __name__="y"} 0`} {
		if got, ok := textfileLine(l, "west"); ok {
			t.Errorf("accepted %q as %q", l, got)
		}
	}
}

// Prometheus refuses a whole page for one sample with the same label twice, so
// one file could take every other's series away.
func TestTextfileLineWithALabelTwice(t *testing.T) {
	for _, l := range []string{`x{a="1",a="2"} 0`, `x{a="1", a="1"} 0`, `x{host="west",host="west"} 0`, `x{a="1",b="2",a="3"} 0`} {
		if got, ok := textfileLine(l, "west"); ok {
			t.Errorf("accepted %q as %q", l, got)
		}
	}
	if _, ok := textfileLine(`x{a="1",ab="1",b="a=2,a=3"} 0`, "west"); !ok {
		t.Error("refused three different labels")
	}
}

// Sixty-four files are read. With one more, whose series are missing nobody
// can tell, so the directory was not read whole, and that is said.
func TestTextfilesBeyondTheCapAreSaid(t *testing.T) {
	dir := t.TempDir()
	add := func(i int) {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%03d.prom", i)), []byte("a 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := range textfileMaxFiles {
		add(i)
	}
	if err := os.WriteFile(filepath.Join(dir, "z.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if files, ok := collectTextfiles(dir, "west", as(0)); !ok || len(files) != textfileMaxFiles {
		t.Errorf("%d files, %v", len(files), ok)
	}
	add(textfileMaxFiles)
	files, ok := collectTextfiles(dir, "west", as(0))
	if ok || len(files) != textfileMaxFiles || !strings.Contains(promTextTextfiles("west", files, ok), "huginn_textfile_ok{host=\"west\"} 0\n") {
		t.Errorf("one too many: %d files, %v", len(files), ok)
	}
}

// A writer's own temporary name, .x.prom, is a file half written.
func TestTextfileHalfWrittenIsNotRead(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{".a.prom", "b.prom", "c.prom.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if files, _ := collectTextfiles(dir, "west", as(0)); len(files) != 1 || files[0].Name != "b.prom" {
		t.Errorf("read %+v, want b.prom alone", files)
	}
}
