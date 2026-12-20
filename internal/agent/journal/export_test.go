package journal_test

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/moriyoshi/wei/internal/agent/journal"
	jt "github.com/moriyoshi/wei/internal/agent/journal/journaltest"
	"io"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
)

func entryBytes(msg string, extra ...jt.Field) []byte {
	f := []jt.Field{{"__CURSOR", "s=aa;i=1;b=bb;m=1;t=1;x=1"}, {"__REALTIME_TIMESTAMP", "1700000000123456"}, {"__SEQNUM", "1"}, {"__SEQNUM_ID", "AA"},
		{"_BOOT_ID", "bb"}, {"PRIORITY", "3"}, {"SYSLOG_IDENTIFIER", "app"}, {"_PID", "42"}, {"_SYSTEMD_UNIT", "app.service"}, {"MESSAGE", msg}}
	return jt.ExportBytes(append(f, extra...)...)
}

func readOne(t *testing.T, b []byte) *journal.Entry {
	t.Helper()
	e, err := journal.NewReader(bytes.NewReader(b), journal.DefaultLimits()).Next()
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestAnEntryOfTheExportFormatIsRead(t *testing.T) {
	e := readOne(t, entryBytes("hello world", jt.Field{"_COMM", "app"}, jt.Field{"CODE_FILE", "main.c"}))
	if e.Cursor != "s=aa;i=1;b=bb;m=1;t=1;x=1" || e.Realtime != 1700000000123456 || e.Seq != 1 || e.SeqID != "AA" || e.Boot != "bb" {
		t.Errorf("%+v", e)
	}
	if e.Priority != 3 || e.Ident != "app" || e.PID != 42 || e.Unit != "app.service" || e.Message != "hello world" {
		t.Errorf("%+v", e)
	}
	if e.Fields["_COMM"] != "app" || e.Fields["CODE_FILE"] != "main.c" || len(e.Fields) != 2 || e.More {
		t.Errorf("fields %v more %v", e.Fields, e.More)
	}
	if e.Truncated || e.Control != 0 || e.Binary || e.Oversize {
		t.Errorf("%+v", e)
	}
}

func TestSeveralEntriesAndTheEndOfTheStream(t *testing.T) {
	var b []byte
	for i := 0; i < 3; i++ {
		b = append(b, entryBytes(fmt.Sprint("m", i))...)
	}
	r := journal.NewReader(bytes.NewReader(b), journal.DefaultLimits())
	for i := 0; i < 3; i++ {
		e, err := r.Next()
		if err != nil || e.Message != fmt.Sprint("m", i) {
			t.Fatalf("%d: %v %v", i, e, err)
		}
	}
	if _, err := r.Next(); err != io.EOF {
		t.Errorf("at the end: %v", err)
	}
	// An end inside an entry is not a clean end.
	one := entryBytes("m")
	_, err := journal.NewReader(bytes.NewReader(one[:len(one)-5]), journal.DefaultLimits()).Next()
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a cut entry: %v", err)
	}
}

func TestAMessageWithNewlinesAndBinaryBytes(t *testing.T) {
	e := readOne(t, entryBytes("line one\nline two\nline three"))
	if e.Message != "line one\nline two\nline three" || e.Binary {
		t.Errorf("%q %v", e.Message, e.Binary)
	}
	e = readOne(t, entryBytes("bad \xff\xfe bytes"))
	if !e.Binary || e.Message != "bad � bytes" && e.Message != "bad �� bytes" {
		t.Errorf("%q binary %v", e.Message, e.Binary)
	}
	e = readOne(t, entryBytes("nul\x00inside"))
	if e.Control != 1 || e.Message != "nul\x00inside" {
		t.Errorf("a NUL is a control character that is kept and counted: %q %d", e.Message, e.Control)
	}
}

func TestControlCharactersAreKeptAndCounted(t *testing.T) {
	msg := "\x1b[2J\x1b[31mred" + string(rune(0x202e)) + "txt\r"
	e := readOne(t, entryBytes(msg))
	if e.Message != msg || e.Control != 4 {
		t.Errorf("%q %d", e.Message, e.Control)
	}
}

func TestALongMessageIsCutAtTheLimitOnACharacter(t *testing.T) {
	msg := strings.Repeat("é", api.LogMaxMessage) // two bytes each
	e := readOne(t, entryBytes(msg))
	if !e.Truncated || len(e.Message) > api.LogMaxMessage || !utf8.ValidString(e.Message) || e.Binary {
		t.Errorf("len %d trunc %v valid %v binary %v", len(e.Message), e.Truncated, utf8.ValidString(e.Message), e.Binary)
	}
	if len(e.Message) < api.LogMaxMessage-1 {
		t.Errorf("only %d bytes kept", len(e.Message))
	}
}

// An entry of many megabytes is skipped without being held: the first 16 KiB of
// its message are kept.
func TestAnEntryOfSeveralMegabytesKeepsTheStartOfItsMessage(t *testing.T) {
	big := "START" + strings.Repeat("x", 6<<20) + "END"
	data := entryBytes(big, jt.Field{"BIGFIELD", strings.Repeat("y", 3<<20)})
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	r := journal.NewReader(bytes.NewReader(data), journal.DefaultLimits())
	e, err := r.Next()
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if !e.Oversize || !e.Truncated || len(e.Message) != api.LogMaxOversize || !strings.HasPrefix(e.Message, "START") {
		t.Errorf("oversize %v truncated %v len %d", e.Oversize, e.Truncated, len(e.Message))
	}
	if e.Size < 9<<20 {
		t.Errorf("size %d", e.Size)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 2<<20 {
		t.Errorf("reading an entry of %d MB allocated %d bytes", len(data)>>20, grew)
	}
	// And the stream goes on after it.
	r = journal.NewReader(bytes.NewReader(append(data, entryBytes("after")...)), journal.DefaultLimits())
	if _, err := r.Next(); err != nil {
		t.Fatal(err)
	}
	if e, err := r.Next(); err != nil || e.Message != "after" {
		t.Errorf("%v %v", e, err)
	}
}

func TestFieldsAreLimited(t *testing.T) {
	var extra []jt.Field
	for i := 0; i < 100; i++ {
		extra = append(extra, jt.Field{fmt.Sprintf("F%03d", i), "v"})
	}
	extra = append(extra, jt.Field{"LONG", strings.Repeat("z", 5000)}, jt.Field{"lower_case", "x"})
	e := readOne(t, entryBytes("m", extra...))
	if len(e.Fields) != api.LogMaxFields || !e.More {
		t.Errorf("%d fields, more %v", len(e.Fields), e.More)
	}
	e = readOne(t, entryBytes("m", jt.Field{"LONG", strings.Repeat("z", 5000)}))
	if len(e.Fields["LONG"]) != api.LogMaxFieldValue || !e.More {
		t.Errorf("a long value: %d, more %v", len(e.Fields["LONG"]), e.More)
	}
	e = readOne(t, entryBytes("m", jt.Field{"lower", "x"}, jt.Field{"A B", "x"}))
	if len(e.Fields) != 0 || !e.More {
		t.Errorf("names that are not the journal's: %v", e.Fields)
	}
}

func TestHostileUnitsAndIdentifiersAreLabelsNotText(t *testing.T) {
	e := readOne(t, entryBytes("m", jt.Field{"SYSLOG_IDENTIFIER", "ev\x1b[1mil\nx" + strings.Repeat("a", 500)}))
	if strings.ContainsAny(e.Ident, "\x1b\n") || len(e.Ident) > api.LogMaxUnit {
		t.Errorf("%q", e.Ident)
	}
}

func TestStreamsThatAreNotTheFormatAreCorrupt(t *testing.T) {
	cases := map[string]string{
		"a name that never ends":  strings.Repeat("A", 500),
		"no name":                 "=value\n\n",
		"binary length too large": "MESSAGE\n\xff\xff\xff\xff\xff\xff\xff\x7f",
		"binary not newline":      "MESSAGE\n\x03\x00\x00\x00\x00\x00\x00\x00abcX",
	}
	for name, in := range cases {
		_, err := journal.NewReader(strings.NewReader(in), journal.DefaultLimits()).Next()
		if !errors.Is(err, journal.ErrCorrupt) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func FuzzReader(f *testing.F) {
	f.Add(entryBytes("hello"))
	f.Add(entryBytes("a\nb\x00c\xff", jt.Field{"X", "y"}))
	f.Add([]byte("MESSAGE\n\x05\x00\x00\x00\x00\x00\x00\x00hello\n\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		lim := journal.DefaultLimits()
		lim.MaxMessage, lim.MaxOversizeMessage, lim.OversizeEntry = 64, 16, 128
		r := journal.NewReader(bytes.NewReader(b), lim)
		for i := 0; i < 1000; i++ {
			e, err := r.Next()
			if err != nil {
				return
			}
			if len(e.Message) > 64+utf8.UTFMax*8 || !utf8.ValidString(e.Message) || len(e.Fields) > lim.MaxFields || len(e.Unit) > 4*api.LogMaxUnit {
				t.Fatalf("%+v", e)
			}
		}
	})
}
