package state

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/byuoitav/common/v2/events"
)

func muteTestManager(t *testing.T) (*RoomStateManager, *[][]AudioBase) {
	t.Helper()
	var requests [][]AudioBase
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/buildings/ITB/rooms/1108" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var payload struct {
			AudioDevices []map[string]interface{} `json:"audioDevices"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		var audio []AudioBase
		for _, device := range payload.AudioDevices {
			if len(device) != 2 {
				t.Errorf("mute request must contain only name and muted: %+v", device)
			}
			audio = append(audio, AudioBase{Name: device["name"].(string), Muted: device["muted"].(bool)})
		}
		requests = append(requests, audio)
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	manager := &RoomStateManager{
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), RoomID: "ITB-1108",
		AvApiAddress: strings.TrimPrefix(server.URL, "http://"),
		RoomState: &AVState{
			Displays: []Display{{Name: "D1"}, {Name: "D2"}, {Name: "D3"}},
			AudioDevices: []AudioDevice{
				{AudioBase: AudioBase{Name: "D1"}, Power: "on", Input: "PC1"},
				{AudioBase: AudioBase{Name: "D2", Muted: true}, Power: "on", Input: "PC1"},
				{AudioBase: AudioBase{Name: "D3"}, Power: "on", Input: "PC2"},
			},
		},
	}
	return manager, &requests
}

func muteEvent(key, value, device string, data interface{}) events.Event {
	return events.Event{Key: key, Value: value, Data: data, TargetDevice: events.BasicDeviceInfo{DeviceID: "ITB-1108-" + device}}
}

func assertMuteStates(t *testing.T, rm *RoomStateManager, want ...bool) {
	t.Helper()
	for i, muted := range want {
		if rm.RoomState.AudioDevices[i].Muted != muted {
			t.Errorf("%s: expected muted=%v, got %v", rm.RoomState.AudioDevices[i].Name, muted, rm.RoomState.AudioDevices[i].Muted)
		}
	}
}

func TestMasterMuteSurvivesHardwareReportsAndInputChanges(t *testing.T) {
	rm, requests := muteTestManager(t)
	// API state events can arrive before the successful UI command event.
	rm.HandleEvent(muteEvent("muted", "true", "D1", nil))
	assertMuteStates(t, rm, true, true, false)
	if len(*requests) != 0 {
		t.Fatal("hardware mute report must not generate an unmute request")
	}
	scope := map[string]interface{}{"preset": "Displays", "audioDevices": []string{"D1", "D2"}}
	rm.HandleEvent(muteEvent("master-mute", "true", "Displays", scope))
	rm.HandleEvent(muteEvent("input", "PC3", "D1", nil))
	count := len(*requests)
	rm.HandleEvent(muteEvent("muted", "false", "D2", nil))
	assertMuteStates(t, rm, true, false, false)
	if len(*requests) != count || !rm.MasterMuted["D2"] {
		t.Fatal("unmute report must preserve the policy without immediately reapplying it")
	}
	// An input change still enforces the existing master-mute policy.
	rm.HandleEvent(muteEvent("input", "PC4", "D1", nil))
	assertMuteStates(t, rm, true, true, false)
	for _, request := range *requests {
		for _, device := range request {
			if !device.Muted {
				t.Fatalf("master mute generated an unmute: %+v", request)
			}
		}
	}
	rm.HandleEvent(muteEvent("master-mute", "false", "Displays", scope))
	assertMuteStates(t, rm, false, false, false)
}

func TestMixMuteAndExplicitUnmuteChooseAnEligibleOutput(t *testing.T) {
	rm, requests := muteTestManager(t)
	rm.HandleEvent(muteEvent("muted", "true", "D1", nil))
	rm.HandleEvent(muteEvent("mix-mute", "true", "D1", "Displays"))
	assertMuteStates(t, rm, true, false, false)
	if err := rm.ResolveRoom(); err != nil {
		t.Fatal(err)
	}
	assertMuteStates(t, rm, true, false, false)
	// Explicitly unmuting D1 selects it even though D2 is cached.
	rm.HandleEvent(muteEvent("mix-mute", "false", "D1", "Displays"))
	assertMuteStates(t, rm, false, true, false)
	count := len(*requests)
	// Echoes of the service's own commands must not issue more commands.
	rm.HandleEvent(muteEvent("muted", "false", "D1", nil))
	rm.HandleEvent(muteEvent("muted", "true", "D2", nil))
	if len(*requests) != count {
		t.Fatal("command echoes generated additional writes")
	}
}

func TestMasterUnmuteKeepsDuplicateOutputsMuted(t *testing.T) {
	rm, requests := muteTestManager(t)
	scope := map[string]interface{}{"preset": "Displays", "audioDevices": []string{"D1", "D2"}}
	rm.HandleEvent(muteEvent("master-mute", "true", "Displays", scope))
	assertMuteStates(t, rm, true, true, false)
	// Hardware reports can arrive on either side of the UI success event.
	count := len(*requests)
	rm.HandleEvent(muteEvent("muted", "false", "D1", nil))
	assertMuteStates(t, rm, false, true, false)
	if len(*requests) != count {
		t.Fatal("unmute report before master-unmute must not generate a re-mute")
	}
	rm.HandleEvent(muteEvent("master-mute", "false", "Displays", scope))
	assertMuteStates(t, rm, false, true, false)
	rm.HandleEvent(muteEvent("muted", "false", "D2", nil))
	assertMuteStates(t, rm, false, true, false)
}

func TestFailedMuteWriteCanBeRetriedWithoutLosingIntent(t *testing.T) {
	rm, _ := muteTestManager(t)
	fail := true
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	rm.AvApiAddress = strings.TrimPrefix(server.URL, "http://")
	scope := map[string]interface{}{"audioDevices": []string{"D1", "D2"}}
	rm.HandleEvent(muteEvent("master-mute", "true", "Displays", scope))
	assertMuteStates(t, rm, false, true, false)
	if !rm.MasterMuted["D1"] {
		t.Fatal("failed write lost the user's mute intent")
	}
	fail = false
	if err := rm.ResolveRoom(); err != nil {
		t.Fatal(err)
	}
	assertMuteStates(t, rm, true, true, false)
	if attempts != 2 {
		t.Fatalf("expected two write attempts, got %d", attempts)
	}
}

func TestMasterUnmutePreservesMixMutes(t *testing.T) {
	rm, _ := muteTestManager(t)
	scope := map[string]interface{}{"preset": "Displays", "audioDevices": []string{"D1", "D2", "D3"}}
	rm.HandleEvent(muteEvent("mix-mute", "true", "D1", nil))
	rm.HandleEvent(muteEvent("master-mute", "true", "Displays", scope))
	assertMuteStates(t, rm, true, true, true)
	rm.HandleEvent(muteEvent("master-mute", "false", "Displays", scope))
	assertMuteStates(t, rm, true, false, false)
	rm.HandleEvent(muteEvent("power", "standby", "D1", nil))
	rm.HandleEvent(muteEvent("power", "on", "D1", nil))
	assertMuteStates(t, rm, true, false, false)
	if len(rm.MasterMuted) != 0 || len(rm.UserMuted) != 0 {
		t.Fatal("power off must clear user mute choices for the next session")
	}
}

func TestVolumeAndInvalidIntentEventsDoNotChangeMuteState(t *testing.T) {
	rm, requests := muteTestManager(t)
	for _, event := range []events.Event{
		muteEvent("volume", "50", "D1", nil),
		muteEvent("master-volume", "50", "Displays", "Displays"),
		muteEvent("mix-level", "50", "D1", "Displays"),
		muteEvent("user-interaction", "master volume set on display page", "CP1", nil),
		muteEvent("master-mute", "invalid", "Displays", nil),
		muteEvent("master-mute", "true", "Displays", "Displays"),
		muteEvent("master-mute", "true", "Displays", map[string]interface{}{"preset": "Displays"}),
		muteEvent("mix-mute", "true", "MIC1", nil),
		muteEvent("mix-mute", "true", "other-room-D1", nil),
	} {
		rm.HandleEvent(event)
		assertMuteStates(t, rm, false, true, false)
	}
	if len(*requests) != 0 {
		t.Fatalf("unexpected requests: %+v", *requests)
	}
}

func TestLegacyMasterMuteAndEmptyScope(t *testing.T) {
	rm, _ := muteTestManager(t)
	rm.HandleEvent(muteEvent("master-mute", "true", "Empty", map[string]interface{}{"audioDevices": []string{}}))
	assertMuteStates(t, rm, false, true, false)
	rm.HandleEvent(muteEvent("user-interaction", "master volume mute on display page", "CP1", nil))
	assertMuteStates(t, rm, true, true, true)
}
