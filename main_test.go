package main

import (
	"testing"

	"github.com/byuoitav/common/v2/events"
)

func TestCheckEvent(t *testing.T) {
	for _, key := range []string{"muted", "input", "power", "master-mute", "mix-mute"} {
		if !checkEvent(events.Event{Key: key}) {
			t.Errorf("must accept %s events", key)
		}
	}
	for _, event := range []events.Event{
		{Key: "volume"}, {Key: "master-volume"}, {Key: "mix-level"},
		{Key: "user-interaction", Value: "master volume set on display page"},
		{Key: "other", Value: "master volume mute on display page"},
	} {
		if checkEvent(event) {
			t.Errorf("must ignore %+v", event)
		}
	}
	if !checkEvent(events.Event{Key: "user-interaction", Value: "master volume mute on display page"}) {
		t.Fatal("must retain legacy master mute compatibility")
	}
}
