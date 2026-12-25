package engine

import (
	"strings"
	"testing"
)

func TestAddedWorktreeReadsGitsWords(t *testing.T) {
	for words, want := range map[string]string{
		"../a": "../a", "-b x ../a main": "../a", "-bx ../a": "../a", "-qfb x ../a": "../a quiet", "--quiet --detach ../a": "../a quiet",
		"--reason why --lock ../a": "../a", "--reason=why ../a -": "../a", "-- -odd": "-odd",
		"": "none", "-b": "none", "--orphan ../a": "none", "--no-checkout ../a": "none", "-h": "none", "--det ../a": "none", "a b c": "none",
	} {
		path, quiet, ok := addedWorktree(strings.Fields(words))
		got := path
		if quiet {
			got += " quiet"
		}
		if !ok {
			got = "none"
		}
		if got != want {
			t.Errorf("%q: %s, want %s", words, got, want)
		}
	}
}
