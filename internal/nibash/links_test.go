package nibash

import (
	"os"
	"testing"
)

func TestALinkIsFoundFromBothEndsOfItsPipeUntilBothAreClosed(t *testing.T) {
	var l links
	var before *link
	// The system may name a later pipe's ends as it did an earlier one's.
	for range 3 {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		l.join(reader, writer)
		found := l.writes(writer)
		if found == nil || found == before || l.reads(reader) != found {
			t.Fatal("the ends of one pipe do not share a link of their own")
		}
		before = found
		l.closing(writer, true)
		writer.Close()
		if l.reads(reader) != found {
			t.Fatal("the reader lost its link as the writer's end closed")
		}
		l.closing(reader, false)
		reader.Close()
		if len(l.byKey) != 0 {
			t.Fatalf("%d names are left of a closed pipe", len(l.byKey))
		}
	}
}
