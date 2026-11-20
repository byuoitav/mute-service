package state

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"github.com/byuoitav/common/v2/events"
)

type RoomStateManager struct {
	Log                *slog.Logger
	RoomID             string
	AvApiAddress       string
	RoomState          *AVState
	AudioPriorityCache map[string]string
	// User choices are independent of mute state reported by hardware or auto-mute.
	MasterMuted map[string]bool
	UserMuted   map[string]bool
}

func (rm *RoomStateManager) HandleEvent(event events.Event) {
	if IsMuteIntentEvent(event) {
		if err := rm.handleMuteIntent(event); err != nil {
			rm.Log.Error("failed to apply mute intent", slog.Any("error", err))
		}
		return
	}
	if event.Key == "power" {
		rm.Log.Debug("power event")
		if event.Value == "standby" && rm.checkPower() {
			rm.powerOff()
		} else if event.Value == "on" && !rm.checkPower() {
			rm.powerOn()
		}
	} else if rm.checkPower() {
		switch event.Key {
		case "muted":
			rm.Log.Debug("muted event")
			mutedStatus, err := strconv.ParseBool(event.Value)
			if err != nil {
				rm.Log.Error("muted event returned a value that is not a boolean")
				return
			}
			if disp, same := rm.compareMute(event.TargetDevice.DeviceID, mutedStatus); !same {
				rm.Log.Debug("mute status change",
					slog.String("device", event.TargetDevice.DeviceID),
					slog.Bool("muted", mutedStatus))
				disp.Muted = mutedStatus

				// Hardware unmute reports can precede their master/mix setting
				// event. Record the state without reapplying the old explicit mute;
				// that setting event will trigger the final policy evaluation.
				if !mutedStatus && !rm.MasterMuted[disp.Name] && !rm.UserMuted[disp.Name] {
					rm.resolveRoom()
				}
			}
		case "input":
			rm.Log.Debug("input event")
			if disp, same := rm.compareInput(event.TargetDevice.DeviceID, event.Value); !same {
				rm.Log.Debug("input change",
					slog.String("device", event.TargetDevice.DeviceID),
					slog.String("input", event.Value))
				disp.Input = event.Value

				rm.resolveRoom()
			}
		}
	}
}

// IsMuteIntentEvent recognizes successful UI commands, rather than button-click
// telemetry (which can precede a failed request). Keep the legacy mute event.
func IsMuteIntentEvent(event events.Event) bool {
	return event.Key == "master-mute" || event.Key == "mix-mute" ||
		(event.Key == "user-interaction" && event.Value == "master volume mute on display page")
}

func (rm *RoomStateManager) handleMuteIntent(event events.Event) error {
	muted := true
	if event.Key != "user-interaction" {
		var err error
		muted, err = strconv.ParseBool(event.Value)
		if err != nil {
			return fmt.Errorf("invalid mute intent: %w", err)
		}
	}
	if rm.MasterMuted == nil {
		rm.MasterMuted = make(map[string]bool)
	}
	if rm.UserMuted == nil {
		rm.UserMuted = make(map[string]bool)
	}
	if rm.AudioPriorityCache == nil {
		rm.AudioPriorityCache = make(map[string]string)
	}
	if event.Key == "mix-mute" {
		// Independent microphones and devices outside this room are not managed.
		id := strings.TrimPrefix(event.TargetDevice.DeviceID, rm.RoomID+"-")
		device := rm.findDisplay(id)
		if device == nil {
			return nil
		}
		rm.UserMuted[id] = muted
		if !muted {
			rm.AudioPriorityCache[device.Input] = id
		}
	} else {
		var names []string
		if event.Key == "user-interaction" {
			// The legacy master mute interaction applied to the whole room.
			for _, device := range rm.RoomState.AudioDevices {
				names = append(names, device.Name)
			}
		} else {
			var scope struct {
				AudioDevices *[]string `json:"audioDevices"`
			}
			body, err := json.Marshal(event.Data)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(body, &scope); err != nil {
				return err
			}
			if scope.AudioDevices == nil {
				return fmt.Errorf("master mute event is missing audioDevices")
			}
			names = *scope.AudioDevices
		}
		for _, name := range names {
			if rm.findDisplay(name) != nil {
				rm.MasterMuted[name] = muted
			}
		}
	}
	if rm.checkPower() {
		return rm.ResolveRoom()
	}
	return nil
}

func (rm *RoomStateManager) resolveRoom() {
	if err := rm.ResolveRoom(); err != nil {
		rm.Log.Error("failed to resolve room muting", slog.Any("error", err))
	}
}

func (rm *RoomStateManager) checkPower() bool {
	for _, disp := range rm.RoomState.AudioDevices {
		if disp.Power == "standby" {
			return false
		}
	}
	return true
}

func (rm *RoomStateManager) powerOn() {
	rm.Log.Debug("power on")
	for i := range rm.RoomState.AudioDevices {
		rm.RoomState.AudioDevices[i].Power = "on"
	}

	rm.ResolveRoom()
}

func (rm *RoomStateManager) powerOff() {
	rm.Log.Debug("power off")
	rm.MasterMuted = nil
	rm.UserMuted = nil
	for i := range rm.RoomState.AudioDevices {
		rm.RoomState.AudioDevices[i].Power = "standby"
		rm.RoomState.AudioDevices[i].Muted = false
	}
}

func (rm *RoomStateManager) compareInput(id, input string) (*AudioDevice, bool) {
	displayID, err := parseDisplayID(id)
	if err != nil {
		return nil, true
	}

	d := rm.findDisplay(displayID)
	if d == nil {
		// display is not an audio device
		return d, true
	}

	return d, d.Input == input
}

func (rm *RoomStateManager) compareMute(id string, muted bool) (*AudioDevice, bool) {
	displayID, err := parseDisplayID(id)
	if err != nil {
		return nil, true
	}

	d := rm.findDisplay(displayID)
	if d == nil {
		// display is not an audio device
		return d, true
	}

	return d, d.Muted == muted
}

func (rm *RoomStateManager) findDisplay(id string) *AudioDevice {
	for i, disp := range rm.RoomState.AudioDevices {
		if disp.Name == id {
			return &rm.RoomState.AudioDevices[i]
		}
	}
	return nil
}

func (rm *RoomStateManager) InitializeRoomState() error {
	rm.Log.Debug("parsing room id")
	bldg, room, err := parseRoomID(rm.RoomID)
	if err != nil {
		rm.Log.Error("failed to parse room id", slog.Any("error", err))
		return err
	}

	rm.Log.Debug("fetching room state from av-api")
	currentState, err := requestAVState("http://"+rm.AvApiAddress+"/buildings/"+bldg+"/rooms/"+room, rm.Log)
	if err != nil {
		rm.Log.Error("failed to request room state from the av-api", slog.Any("error", err))
		return err
	}

	rm.RoomState = currentState
	rm.Log.Debug("room state initialized", slog.Any("state", rm.RoomState))

	return nil
}

func (rm *RoomStateManager) ResolveRoom() error {
	if rm.AudioPriorityCache == nil {
		rm.AudioPriorityCache = make(map[string]string)
	}
	previous := make(map[string]bool)
	for _, device := range rm.RoomState.AudioDevices {
		previous[device.Name] = device.Muted
	}
	rm.Log.Debug("current room state", slog.Any("state", rm.RoomState))
	rm.Log.Debug("grouping displays with similar inputs")
	displayGroups := groupDisplays(rm.RoomState)
	rm.Log.Debug("display groups created", slog.Any("groups", displayGroups))

	rm.Log.Debug("muting duplicates across all display groups")
	for input, group := range displayGroups {
		var eligible []string
		for _, name := range group {
			if rm.MasterMuted[name] || rm.UserMuted[name] {
				rm.findDisplay(name).Muted = true
			} else {
				eligible = append(eligible, name)
			}
		}
		group = eligible
		if len(group) >= 2 {
			rm.muteDuplicateDisplays(input, group, rm.RoomState)
		} else if len(group) == 1 {
			rm.AudioPriorityCache[input] = group[0]
			d := rm.findDisplay(group[0])
			d.Muted = false
		}
	}
	rm.Log.Debug("room state after muting duplicates", slog.Any("state", rm.RoomState))
	var changes []AudioDevice
	for _, device := range rm.RoomState.AudioDevices {
		if device.Muted != previous[device.Name] {
			changes = append(changes, device)
		}
	}
	if len(changes) == 0 {
		return nil
	}

	rm.Log.Debug("parsing room id")
	bldg, room, err := parseRoomID(rm.RoomID)
	if err != nil {
		rm.Log.Error("failed to parse room id", slog.Any("error", err))
		return err
	}

	rm.Log.Debug("sending updated room state to av-api")
	if err := updateAVState("http://"+rm.AvApiAddress+"/buildings/"+bldg+"/rooms/"+room, &AVState{AudioDevices: changes}, rm.Log); err != nil {
		// Keep observed state on failure so the next event can retry the changes.
		for i := range rm.RoomState.AudioDevices {
			rm.RoomState.AudioDevices[i].Muted = previous[rm.RoomState.AudioDevices[i].Name]
		}
		rm.Log.Error("failed to update room state on av-api")
		return err
	}
	return nil
}

// Export checkPower so it can be used by HTTP endpoints
func (rm *RoomStateManager) CheckPower() bool {
	return rm.checkPower()
}

// Export groupDisplays so it can be used by HTTP endpoints
func GroupDisplays(state *AVState) map[string][]string {
	return groupDisplays(state)
}

func groupDisplays(state *AVState) map[string][]string {
	inputGroups := make(map[string][]string)
	for _, disp := range state.Displays {
		for _, audioDev := range state.AudioDevices {
			if disp.Name == audioDev.Name {
				if _, ok := inputGroups[audioDev.Input]; !ok {
					inputGroups[audioDev.Input] = []string{disp.Name}
				} else {
					inputGroups[audioDev.Input] = append(inputGroups[audioDev.Input], disp.Name)
				}
			}
		}
	}
	return inputGroups
}

func (rm *RoomStateManager) muteDuplicateDisplays(input string, displays []string, state *AVState) {
	chosenDisplay := -1

	// Step 1: Check audio priority cache for previously selected displays
	if _, ok := rm.AudioPriorityCache[input]; ok {
		for i, disp := range displays {
			if disp == rm.AudioPriorityCache[input] {
				chosenDisplay = i
			}
		}
	}

	// Step 2: If no cached preference exists, default to lowest numbered display
	if chosenDisplay == -1 {
		lowestDisplayNum := 100
		chosenDisplay = 0
		for i, disp := range displays {
			num, err := parseDisplayNumber(disp)
			if err == nil && num < lowestDisplayNum {
				lowestDisplayNum = num
				chosenDisplay = i
			}
		}
	}

	// Step 3: Remember this choice for future input changes (maintains cache)
	rm.AudioPriorityCache[input] = displays[chosenDisplay]

	// Step 4: Apply the muting - unmute chosen display, mute others with same input
	for i := range state.AudioDevices {
		if state.AudioDevices[i].Name == displays[chosenDisplay] {
			state.AudioDevices[i].Muted = false
		} else if state.AudioDevices[i].Input == input {
			state.AudioDevices[i].Muted = true
		}
	}
}

func parseDisplayNumber(displayName string) (int, error) {
	re, err := regexp.Compile(`D([0-9]+)`)
	if err != nil {
		return -1, err
	}

	r := re.FindStringSubmatch(displayName)
	if len(r) < 2 {
		return -1, fmt.Errorf("failed to parse display name; not expected format: `D#`")
	}
	return strconv.Atoi(r[1])
}

func parseRoomID(id string) (string, string, error) {
	tokens := strings.Split(id, "-")
	if len(tokens) < 2 {
		return "", "", fmt.Errorf("invalid room id: %s", id)
	}
	return tokens[0], tokens[1], nil
}

func parseDisplayID(deviceID string) (string, error) {
	tokens := strings.Split(deviceID, "-")
	if len(tokens) < 3 {
		return "", fmt.Errorf("invalid device id: %s", deviceID)
	}
	return tokens[2], nil
}
