package state

import "testing"

// Replay the captured hardware reports around the existing master setting
// event. No output selected to play should receive an intermediate re-mute.
func TestMasterUnmuteDoesNotRemuteSelectedOutput(t *testing.T) {
	for _, inputs := range []string{"same input", "different inputs"} {
		for _, preferred := range []string{"D1", "D2"} {
			for _, order := range []string{"reports first", "setting first", "setting between reports"} {
				t.Run(inputs+"/"+preferred+"/"+order, func(t *testing.T) {
					rm, requests := muteTestManager(t)
					if inputs == "different inputs" {
						rm.RoomState.AudioDevices[1].Input = "PC3"
					}
					rm.AudioPriorityCache = map[string]string{"PC1": preferred}
					scope := map[string]interface{}{"audioDevices": []string{"D1", "D2"}}
					rm.HandleEvent(muteEvent("master-mute", "true", "Displays", scope))
					assertMuteStates(t, rm, true, true, false)
					*requests = nil

					release := func() { rm.HandleEvent(muteEvent("master-mute", "false", "Displays", scope)) }
					if order == "setting first" {
						release()
					}
					rm.HandleEvent(muteEvent("muted", "false", "D1", nil))
					if order == "setting between reports" {
						release()
					}
					rm.HandleEvent(muteEvent("muted", "false", "D2", nil))
					if order == "reports first" {
						release()
					}
					if inputs == "same input" {
						assertMuteStates(t, rm, preferred != "D1", preferred != "D2", false)
					} else {
						assertMuteStates(t, rm, false, false, false)
					}
					for _, request := range *requests {
						for _, device := range request {
							if device.Name == "D3" {
								t.Fatal("unmute changed an unrelated output")
							}
							if device.Muted && (inputs == "different inputs" || device.Name == preferred) {
								t.Fatalf("unexpected intermediate re-mute: %+v", device)
							}
						}
					}
					// Final command reports and repeated UI setting events are harmless.
					count := len(*requests)
					for _, device := range rm.RoomState.AudioDevices[:2] {
						value := "false"
						if device.Muted {
							value = "true"
						}
						rm.HandleEvent(muteEvent("muted", value, device.Name, nil))
					}
					release()
					if len(*requests) != count {
						t.Fatal("final event echoes generated more commands")
					}
				})
			}
		}
	}
}

func TestMixUnmuteWaitsForSettingWithoutRemutingSelectedOutput(t *testing.T) {
	rm, requests := muteTestManager(t)
	rm.HandleEvent(muteEvent("mix-mute", "true", "D1", "Displays"))
	assertMuteStates(t, rm, true, false, false)
	*requests = nil
	rm.HandleEvent(muteEvent("muted", "false", "D1", nil))
	assertMuteStates(t, rm, false, false, false)
	if len(*requests) != 0 || !rm.UserMuted["D1"] {
		t.Fatal("report must record observed state and preserve the existing user setting without issuing commands")
	}
	rm.HandleEvent(muteEvent("mix-mute", "false", "D1", "Displays"))
	assertMuteStates(t, rm, false, true, false)
	if len(*requests) != 1 || len((*requests)[0]) != 1 || (*requests)[0][0].Name != "D2" || !(*requests)[0][0].Muted {
		t.Fatalf("expected only the duplicate output to be muted: %+v", *requests)
	}
}

func TestUnmuteWithoutExplicitMuteStillSuppressesDuplicateAudio(t *testing.T) {
	rm, requests := muteTestManager(t)
	rm.HandleEvent(muteEvent("muted", "false", "D2", nil))
	assertMuteStates(t, rm, false, true, false)
	if len(*requests) != 1 || len((*requests)[0]) != 1 || (*requests)[0][0].Name != "D2" || !(*requests)[0][0].Muted {
		t.Fatalf("expected ordinary duplicate suppression to remain active: %+v", *requests)
	}
}
