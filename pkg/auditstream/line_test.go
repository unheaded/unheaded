// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auditstream

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

var when = time.Date(2026, 12, 26, 11, 33, 11, 844990000, time.UTC)

func record(data string) Record {
	return Record{Source: "journal", At: "2026-12-26T11:33:11Z", Place: "s=1;i=2", Data: []byte(data)}
}

func two(t *testing.T) (first, second []byte, head Head) {
	t.Helper()
	h := Head{Life: NewLife()}
	a, h1, err := h.Next("west/full", when, record(`{"cmd":"a <b> & \"c\"  é"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, h2, err := h1.Next("west/full", when, record(`{"cmd":"b"}`))
	if err != nil {
		t.Fatal(err)
	}
	return a, b, h2
}

func TestLine_WrittenAndRead(t *testing.T) {
	a, b, h2 := two(t)
	la, err := Parse(a)
	if err != nil {
		t.Fatal(err)
	}
	lb, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if la.N != 1 || la.Prev != NoHash || lb.N != 2 || lb.Prev != la.Hash || lb.Head() != h2 {
		t.Fatalf("not a chain: %+v %+v", la, lb)
	}
	if la.Time != "2026-12-26T11:33:11.844990Z" || la.Source != "journal" || la.Place != "s=1;i=2" || string(la.Data) != `{"cmd":"a <b> & \"c\"  é"}` {
		t.Fatalf("read back as %+v", la)
	}
}

// Every byte of a line is under its hash or is the hash.
func TestLine_EveryByteCounts(t *testing.T) {
	_, b, _ := two(t)
	for i := range b {
		for _, x := range []byte{1, 0x20, 0x80} {
			c := bytes.Clone(b)
			c[i] ^= x
			if l, err := Parse(c); err == nil {
				t.Fatalf("byte %d changed to %q is still a line: %+v", i, c[i], l)
			}
		}
	}
}

// remade is a line whose hash is right for what it says.
func remade(body string) []byte { return []byte(body + `,"h":"` + sum([]byte(body)) + `"}`) }

func TestLine_OneSpelling(t *testing.T) {
	_, b, _ := two(t)
	body, _, _ := strings.Cut(string(b), `,"h":`)
	if _, err := Parse(remade(body)); err != nil {
		t.Fatalf("the test's own line: %v", err)
	}
	for name, c := range map[string][2]string{
		"space":          {`"n":2`, `"n": 2`},
		"twice":          {`"n":2`, `"n":2,"n":2`},
		"other case":     {`"n":2`, `"N":2`},
		"unknown key":    {`"n":2`, `"n":2,"x":1`},
		"escaped":        {`"journal"`, `"\u006aournal"`},
		"version":        {`"v":1`, `"v":2`},
		"number 0":       {`"n":2`, `"n":0`},
		"follows none":   {`"n":2`, `"n":1`},
		"stream":         {`west/full`, `west/../full`},
		"stream up":      {`west/full`, `../full`},
		"stream part":    {`west/full`, `west`},
		"source":         {`"journal"`, `"Journal"`},
		"time":           {`11.844990Z`, `11.84499Z`},
		"data no object": {`{"cmd":"b"}`, `["b"]`},
		"data spaced":    {`{"cmd":"b"}`, `{"cmd": "b"}`},
		"no data":        {`{"cmd":"b"}`, `null`},
	} {
		if !strings.Contains(body, c[0]) {
			t.Fatalf("%s: the line has no %s", name, c[0])
		}
		if l, err := Parse(remade(strings.Replace(body, c[0], c[1], 1))); err == nil {
			t.Errorf("%s: taken as %+v", name, l)
		}
	}
	if _, err := Parse(append(bytes.Clone(b), " {}"...)); err == nil {
		t.Error("something after the line is taken")
	}
	if _, err := Parse([]byte(body + `,"h":"` + strings.Repeat("1", 96) + `"}`)); !errors.Is(err, ErrHash) {
		t.Errorf("a wrong hash is %v", err)
	}
}

func TestLine_ASizeThatIsTooMuch(t *testing.T) {
	big := func(n int) error {
		_, _, err := Head{Life: NewLife()}.Next("west/full", when, record(`{"a":"`+strings.Repeat("x", n)+`"}`))
		return err
	}
	if err := big(MaxLine - 1000); err != nil {
		t.Errorf("under the size: %v", err)
	}
	if big(MaxLine) == nil {
		t.Error("over the size, and taken")
	}
}

// A person can check a line with nothing of this project.
func TestLine_ByHand(t *testing.T) {
	tool, err := exec.LookPath("sha384sum")
	if err != nil {
		t.Skip("no sha384sum")
	}
	_, b, h := two(t)
	body, _, _ := strings.Cut(string(b), `,"h":`)
	cmd := exec.Command(tool)
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.Output()
	if err != nil || !strings.HasPrefix(string(out), h.Hash+" ") {
		t.Fatalf("sha384sum says %s (%v), the line %s", out, err, h.Hash)
	}
}

func TestHead_Judge(t *testing.T) {
	life, other := NewLife(), NewLife()
	hash := func(c string) string { return strings.Repeat(c, 96) }
	h := Head{Life: life, N: 5, Hash: hash("5")}
	for name, c := range map[string]struct {
		h    Head
		l    Line
		want Verdict
	}{
		"next":            {h, Line{Life: life, N: 6, Prev: hash("5")}, Next},
		"after another":   {h, Line{Life: life, N: 6, Prev: hash("4")}, Fork},
		"the same":        {h, Line{Life: life, N: 5, Hash: hash("5")}, Same},
		"another at 5":    {h, Line{Life: life, N: 5, Hash: hash("6")}, Old},
		"older":           {h, Line{Life: life, N: 2, Hash: hash("2")}, Old},
		"one missing":     {h, Line{Life: life, N: 7, Prev: hash("6")}, Gap},
		"another life":    {h, Line{Life: other, N: 1, Prev: NoHash}, Begins},
		"its middle":      {h, Line{Life: other, N: 6, Prev: hash("5")}, Gap},
		"first of all":    {Head{}, Line{Life: life, N: 1, Prev: NoHash}, Begins},
		"first, in order": {Head{Life: life}, Line{Life: life, N: 1, Prev: NoHash}, Next},
		"not from 1":      {Head{Life: life}, Line{Life: life, N: 2, Prev: hash("1")}, Gap},
	} {
		if got := c.h.Judge(&c.l); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestOf(t *testing.T) {
	_, _, h := two(t)
	got, err := ParseOf(h.Of())
	if err != nil || got != h {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range []string{"", h.Life, h.Life + ":0:" + h.Hash, h.Life + ":x:" + h.Hash, "x:1:" + h.Hash, h.Life + ":1:x", h.Of() + ":"} {
		if _, err := ParseOf(bad); err == nil {
			t.Errorf("%q is a place", bad)
		}
	}
}

func TestReadLine(t *testing.T) {
	r := NewReader(strings.NewReader("a\n\nbc\nrest"))
	for _, want := range []string{"a", "", "bc"} {
		if b, err := ReadLine(r); err != nil || string(b) != want {
			t.Fatalf("%q %v, want %q", b, err, want)
		}
	}
	if _, err := ReadLine(r); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a cut line is %v", err)
	}
	if _, err := ReadLine(bufio.NewReader(strings.NewReader(""))); !errors.Is(err, io.EOF) {
		t.Errorf("the end is %v", err)
	}
	if _, err := ReadLine(NewReader(strings.NewReader(strings.Repeat("x", MaxLine+1) + "\n"))); !errors.Is(err, ErrTooLong) {
		t.Errorf("a long line is %v", err)
	}
}

func TestMessage(t *testing.T) {
	var b bytes.Buffer
	in := Hello{Hello: 1, Stream: "west/full", Life: "x"}
	if err := WriteMessage(&b, in); err != nil {
		t.Fatal(err)
	}
	var out Hello
	if err := ReadMessage(NewReader(&b), &out); err != nil || out != in {
		t.Fatalf("%+v %v", out, err)
	}
	for _, bad := range []string{"{\"hello\":1,\"list\":true}\n", "x\n", `{"stream":"` + strings.Repeat("x", 2000) + "\"}\n"} {
		if ReadMessage(NewReader(strings.NewReader(bad)), &out) == nil {
			t.Errorf("%.40q is a message", bad)
		}
	}
}

func FuzzParse(f *testing.F) {
	h := Head{Life: strings.Repeat("a", 32)}
	b, _, _ := h.Next("west/full", when, record(`{"a":[1,"\u2028"]}`))
	f.Add(b)
	f.Add([]byte(`{"v":1}`))
	f.Fuzz(func(t *testing.T, in []byte) {
		l, err := Parse(in)
		if err != nil {
			return
		}
		if again := l.close(l.body()); !bytes.Equal(again, in) || bytes.ContainsAny(in, "\n\r") {
			t.Fatalf("taken, and written as %q", again)
		}
	})
}

// Whatever a source says becomes a line, or is refused as a whole.
func FuzzNext(f *testing.F) {
	f.Add("journal", "at", "place\xff\n", []byte(`{"a":1}`))
	f.Fuzz(func(t *testing.T, src, at, place string, data []byte) {
		b, head, err := Head{Life: strings.Repeat("a", 32)}.Next("west/full", when, Record{src, at, place, data})
		if err != nil {
			return
		}
		if l, err := Parse(b); err != nil || l.Head() != head {
			t.Fatalf("%q does not read back: %v", b, err)
		}
	})
}
