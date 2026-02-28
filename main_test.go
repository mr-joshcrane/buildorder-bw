package main

import (
	"testing"
	"time"

	"github.com/icza/screp/rep"
	"github.com/icza/screp/rep/repcmd"
	"github.com/icza/screp/rep/repcore"
)

func TestTerranBuildingDeduplication(t *testing.T) {
	tests := []struct {
		name     string
		replay   *rep.Replay
		expected map[string]int
	}{
		{
			name:   "Same SCV spam building",
			replay: createSCVSpamReplay(t),
			expected: map[string]int{
				"Barracks": 1, // 3 rapid commands should deduplicate to 1
			},
		},
		{
			name:   "Two SCVs within short timeframe",
			replay: createTwoSCVsReplay(t),
			expected: map[string]int{
				"Supply Depot": 2, // Different SCVs both legitimate
			},
		},
		{
			name:   "SCV builds full building then builds another",
			replay: createCompleteThenBuildReplay(t),
			expected: map[string]int{
				"Factory": 2, // First completes, second is new legitimate build
			},
		},
		{
			name:   "SCV building then explicit cancel",
			replay: createExplicitCancelReplay(t),
			expected: map[string]int{
				"Barracks": 0, // Build then cancel should not appear
			},
		},
		{
			name:   "SCV builds, gets interrupted, tries again",
			replay: createInterruptedBuildReplay(t),
			expected: map[string]int{
				"Factory": 1, // Interrupted build + retry should deduplicate to 1
			},
		},
		{
			name:   "SCV builds, cancelled by move command",
			replay: createMoveCancelReplay(t),
			expected: map[string]int{
				"Barracks": 1, // Build cancelled by move should deduplicate to 1
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buildOrders := extractBuildOrders(tt.replay, 10*time.Minute, false, false)

			if len(buildOrders) == 0 {
				t.Fatal("No build orders extracted")
			}

			var terranBuildOrder *BuildOrder
			for i := range buildOrders {
				if buildOrders[i].Race.Name == "Terran" {
					terranBuildOrder = &buildOrders[i]
					break
				}
			}

			if terranBuildOrder == nil {
				t.Fatal("No Terran build order found")
			}

			buildingCounts := make(map[string]int)
			for _, entry := range terranBuildOrder.Entries {
				if entry.Action == "Build" {
					buildingCounts[entry.Target]++
				}
			}

			for building, expectedCount := range tt.expected {
				if actualCount := buildingCounts[building]; actualCount != expectedCount {
					t.Errorf("Expected %d %s, got %d", expectedCount, building, actualCount)
				}
			}
		})
	}
}

// Scenario 1: Same SCV spam building (should deduplicate to 1)
func createSCVSpamReplay(t *testing.T) *rep.Replay {
	scv1 := repcmd.UnitTag(0x1001)

	commands := []repcmd.Cmd{
		// Select SCV1
		&repcmd.SelectCmd{
			Base:     &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeSelect},
			UnitTags: []repcmd.UnitTag{scv1},
		},
		// SCV1 spam clicks Barracks 3 times within 2 seconds
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 120, PlayerID: 0, Type: repcmd.TypeBuild},
			Unit: repcmd.UnitByID(0x6F), // Barracks
			Pos:  repcore.Point{X: 100, Y: 100},
		},
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 125, PlayerID: 0, Type: repcmd.TypeBuild},
			Unit: repcmd.UnitByID(0x6F), // Barracks
			Pos:  repcore.Point{X: 100, Y: 100},
		},
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 130, PlayerID: 0, Type: repcmd.TypeBuild},
			Unit: repcmd.UnitByID(0x6F), // Barracks
			Pos:  repcore.Point{X: 100, Y: 100},
		},
	}

	return createReplayWithCommands(commands)
}

// Scenario 2: Two SCVs within short timeframe (both legitimate)
func createTwoSCVsReplay(t *testing.T) *rep.Replay {
	scv1 := repcmd.UnitTag(0x1001)
	scv2 := repcmd.UnitTag(0x1002)

	commands := []repcmd.Cmd{
		// Select SCV1
		&repcmd.SelectCmd{
			Base:     &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeSelect},
			UnitTags: []repcmd.UnitTag{scv1},
		},
		// SCV1 builds Supply Depot
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 120, PlayerID: 0, Type: repcmd.TypeBuild},
			Unit: repcmd.UnitByID(0x6D), // Supply Depot
			Pos:  repcore.Point{X: 100, Y: 100},
		},
		// Select SCV2 shortly after
		&repcmd.SelectCmd{
			Base:     &repcmd.Base{Frame: 150, PlayerID: 0, Type: repcmd.TypeSelect},
			UnitTags: []repcmd.UnitTag{scv2},
		},
		// SCV2 builds Supply Depot
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 160, PlayerID: 0, Type: repcmd.TypeBuild},
			Unit: repcmd.UnitByID(0x6D), // Supply Depot
			Pos:  repcore.Point{X: 200, Y: 200},
		},
	}

	return createReplayWithCommands(commands)
}

// Scenario 3: SCV builds full building, then builds another (both legitimate)
func createCompleteThenBuildReplay(t *testing.T) *rep.Replay {
	scv1 := repcmd.UnitTag(0x1001)
	// Factory takes ~60 seconds to build = ~1400 frames

	commands := []repcmd.Cmd{
		// Select SCV1
		&repcmd.SelectCmd{
			Base:     &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeSelect},
			UnitTags: []repcmd.UnitTag{scv1},
		},
		// SCV1 builds Factory
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 120, PlayerID: 0, Type: repcmd.TypeBuild},
			Unit: repcmd.UnitByID(0x71), // Factory
			Pos:  repcore.Point{X: 100, Y: 100},
		},
		// Much later (after Factory completes), same SCV builds another Factory
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 1600, PlayerID: 0, Type: repcmd.TypeBuild}, // ~62 seconds later
			Unit: repcmd.UnitByID(0x71),                                          // Factory
			Pos:  repcore.Point{X: 200, Y: 200},
		},
	}

	return createReplayWithCommands(commands)
}

// Scenario 4: SCV building then explicit cancel (should not appear)
func createExplicitCancelReplay(t *testing.T) *rep.Replay {
	scv1 := repcmd.UnitTag(0x1001)

	commands := []repcmd.Cmd{
		// Select SCV1
		&repcmd.SelectCmd{
			Base:     &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeSelect},
			UnitTags: []repcmd.UnitTag{scv1},
		},
		// SCV1 builds Barracks
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 120, PlayerID: 0, Type: repcmd.TypeBuild},
			Unit: repcmd.UnitByID(0x6F), // Barracks
			Pos:  repcore.Point{X: 100, Y: 100},
		},
		// Cancel build shortly after
		&repcmd.GeneralCmd{
			Base: &repcmd.Base{Frame: 200, PlayerID: 0, Type: repcmd.TypeCancelBuild},
			Data: []byte{}, // Cancel build command
		},
	}

	return createReplayWithCommands(commands)
}

// Scenario 5: SCV builds, gets interrupted/blocked, tries again (deduplicate)
func createInterruptedBuildReplay(t *testing.T) *rep.Replay {
	scv1 := repcmd.UnitTag(0x1001)

	commands := []repcmd.Cmd{
		// Select SCV1
		&repcmd.SelectCmd{
			Base:     &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeSelect},
			UnitTags: []repcmd.UnitTag{scv1},
		},
		// SCV1 tries to build Factory
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 120, PlayerID: 0, Type: repcmd.TypeBuild},
			Unit: repcmd.UnitByID(0x71), // Factory
			Pos:  repcore.Point{X: 100, Y: 100},
		},
		// Gets interrupted/blocked, tries again 30 seconds later (still within spam window)
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 800, PlayerID: 0, Type: repcmd.TypeBuild}, // ~30 seconds later
			Unit: repcmd.UnitByID(0x71),                                         // Factory
			Pos:  repcore.Point{X: 100, Y: 100},
		},
	}

	return createReplayWithCommands(commands)
}

// Scenario 6: SCV builds, cancelled by move command (deduplicate)
func createMoveCancelReplay(t *testing.T) *rep.Replay {
	scv1 := repcmd.UnitTag(0x1001)

	commands := []repcmd.Cmd{
		// Select SCV1
		&repcmd.SelectCmd{
			Base:     &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeSelect},
			UnitTags: []repcmd.UnitTag{scv1},
		},
		// SCV1 builds Barracks
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 120, PlayerID: 0, Type: repcmd.TypeBuild},
			Unit: repcmd.UnitByID(0x6F), // Barracks
			Pos:  repcore.Point{X: 100, Y: 100},
		},
		// Player moves SCV away (cancelling build)
		&repcmd.TargetedOrderCmd{
			Base:  &repcmd.Base{Frame: 200, PlayerID: 0, Type: repcmd.TypeTargetedOrder},
			Pos:   repcore.Point{X: 300, Y: 300}, // Move away
			Order: repcmd.OrderByID(repcmd.OrderIDMove),
		},
		// SCV tries to build again shortly after
		&repcmd.BuildCmd{
			Base: &repcmd.Base{Frame: 250, PlayerID: 0, Type: repcmd.TypeBuild},
			Unit: repcmd.UnitByID(0x6F), // Barracks
			Pos:  repcore.Point{X: 100, Y: 100},
		},
	}

	return createReplayWithCommands(commands)
}

func TestProtossBuildingDeduplication(t *testing.T) {
	tests := []struct {
		name     string
		replay   *rep.Replay
		expected map[string]int
	}{
		{
			name:   "Probe spam clicking same building at same location",
			replay: createProtossSpamReplay(t),
			expected: map[string]int{
				"Robotics Facility (1st)": 1, // 3 rapid commands at same location should deduplicate to 1
			},
		},
		{
			name:   "Two buildings at different locations within short time",
			replay: createProtossDifferentLocationReplay(t),
			expected: map[string]int{
				"Gateway (1st)": 1, // First gateway
				"Gateway (2nd)": 1, // Second gateway at different location
			},
		},
		{
			name:   "Same building type with different positions",
			replay: createProtossDifferentPositionReplay(t),
			expected: map[string]int{
				"Pylon": 2, // Pylons don't get count annotations, so use base name
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buildOrders := extractBuildOrders(tt.replay, 10*time.Minute, false, false)

			// Apply post-processing: add building count annotations (like main does)
			for i := range buildOrders {
				addBuildingCountAnnotations(&buildOrders[i])
			}

			if len(buildOrders) == 0 {
				t.Fatal("No build orders extracted")
			}

			var protossBuildOrder *BuildOrder
			for i := range buildOrders {
				if buildOrders[i].Race.Name == "Protoss" {
					protossBuildOrder = &buildOrders[i]
					break
				}
			}

			if protossBuildOrder == nil {
				t.Fatal("No Protoss build order found")
			}

			buildingCounts := make(map[string]int)
			for _, entry := range protossBuildOrder.Entries {
				if entry.Action == "Build" {
					buildingCounts[entry.Target]++
				}
			}

			for building, expectedCount := range tt.expected {
				if actualCount := buildingCounts[building]; actualCount != expectedCount {
					t.Errorf("Expected %d %s, got %d", expectedCount, building, actualCount)
				}
			}
		})
	}
}

// Scenario 1: Probe spam clicking same building at same location (should deduplicate)
func createProtossSpamReplay(t *testing.T) *rep.Replay {
	commands := []repcmd.Cmd{
		// 3 rapid Robotics Facility commands at same location within 1 second
		&repcmd.BuildCmd{
			Base:  &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeBuild},
			Order: repcmd.OrderByID(repcmd.OrderIDPlaceProtossBuilding),
			Unit:  repcmd.UnitByID(0x9B), // Robotics Facility
			Pos:   repcore.Point{X: 100, Y: 100},
		},
		&repcmd.BuildCmd{
			Base:  &repcmd.Base{Frame: 110, PlayerID: 0, Type: repcmd.TypeBuild},
			Order: repcmd.OrderByID(repcmd.OrderIDPlaceProtossBuilding),
			Unit:  repcmd.UnitByID(0x9B),         // Robotics Facility
			Pos:   repcore.Point{X: 100, Y: 100}, // Same position
		},
		&repcmd.BuildCmd{
			Base:  &repcmd.Base{Frame: 120, PlayerID: 0, Type: repcmd.TypeBuild},
			Order: repcmd.OrderByID(repcmd.OrderIDPlaceProtossBuilding),
			Unit:  repcmd.UnitByID(0x9B),         // Robotics Facility
			Pos:   repcore.Point{X: 100, Y: 100}, // Same position
		},
	}

	return createProtossReplayWithCommands(commands)
}

// Scenario 2: Two buildings at different locations within short time (both legitimate)
func createProtossDifferentLocationReplay(t *testing.T) *rep.Replay {
	commands := []repcmd.Cmd{
		// Two Gateway commands at different locations within 1 second
		&repcmd.BuildCmd{
			Base:  &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeBuild},
			Order: repcmd.OrderByID(repcmd.OrderIDPlaceProtossBuilding),
			Unit:  repcmd.UnitByID(0xA0), // Gateway
			Pos:   repcore.Point{X: 100, Y: 100},
		},
		&repcmd.BuildCmd{
			Base:  &repcmd.Base{Frame: 120, PlayerID: 0, Type: repcmd.TypeBuild},
			Order: repcmd.OrderByID(repcmd.OrderIDPlaceProtossBuilding),
			Unit:  repcmd.UnitByID(0xA0),         // Gateway
			Pos:   repcore.Point{X: 300, Y: 300}, // Far away position
		},
	}

	return createProtossReplayWithCommands(commands)
}

// Scenario 3: Same building type at different positions (both legitimate)
func createProtossDifferentPositionReplay(t *testing.T) *rep.Replay {
	commands := []repcmd.Cmd{
		// Two Pylon commands at different positions
		&repcmd.BuildCmd{
			Base:  &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeBuild},
			Order: repcmd.OrderByID(repcmd.OrderIDPlaceProtossBuilding),
			Unit:  repcmd.UnitByID(0x9C), // Pylon
			Pos:   repcore.Point{X: 100, Y: 100},
		},
		&repcmd.BuildCmd{
			Base:  &repcmd.Base{Frame: 220, PlayerID: 0, Type: repcmd.TypeBuild},
			Order: repcmd.OrderByID(repcmd.OrderIDPlaceProtossBuilding),
			Unit:  repcmd.UnitByID(0x9C),         // Pylon
			Pos:   repcore.Point{X: 200, Y: 200}, // Different position
		},
	}

	return createProtossReplayWithCommands(commands)
}

// Helper function to create Protoss replay with given commands
func createProtossReplayWithCommands(commands []repcmd.Cmd) *rep.Replay {
	players := []*rep.Player{
		{
			ID:   0,
			Name: "TestProtoss",
			Race: repcore.RaceProtoss,
		},
	}

	return &rep.Replay{
		Header: &rep.Header{
			Players: players,
			Frames:  repcore.Frame(2000),
		},
		Commands: &rep.Commands{
			Cmds: commands,
		},
	}
}

// Helper function to create replay with given commands
func createReplayWithCommands(commands []repcmd.Cmd) *rep.Replay {
	players := []*rep.Player{
		{
			ID:   0,
			Name: "TestTerran",
			Race: repcore.RaceTerran,
		},
	}

	return &rep.Replay{
		Header: &rep.Header{
			Players: players,
			Frames:  repcore.Frame(2000),
		},
		Commands: &rep.Commands{
			Cmds: commands,
		},
	}
}

// Helper function to create Zerg replay with given commands
func createZergReplayWithCommands(commands []repcmd.Cmd) *rep.Replay {
	players := []*rep.Player{
		{
			ID:   0,
			Name: "TestZerg",
			Race: repcore.RaceZerg,
		},
	}

	return &rep.Replay{
		Header: &rep.Header{
			Players: players,
			Frames:  repcore.Frame(2000),
		},
		Commands: &rep.Commands{
			Cmds: commands,
		},
	}
}

func TestZergMorphDeduplication(t *testing.T) {
	tests := []struct {
		name     string
		replay   *rep.Replay
		expected map[string]int
	}{
		{
			name:   "Drone spam morphing same building rapidly",
			replay: createZergSpawnPoolSpamReplay(t),
			expected: map[string]int{
				"Spawning Pool": 1, // 3 rapid morph commands should deduplicate to 1
			},
		},
		{
			name:   "Drone morphs, gets interrupted, retries within window",
			replay: createZergInterruptedMorphReplay(t),
			expected: map[string]int{
				"Spawning Pool": 1, // Interrupted morph + retry should deduplicate to 1
			},
		},
		{
			name:   "Two legitimate different building morphs",
			replay: createZergTwoDifferentMorphsReplay(t),
			expected: map[string]int{
				"Spawning Pool": 1,
				"Extractor":     1,
			},
		},
		{
			name:   "Hatchery morphed after full build time (legitimate second hatchery)",
			replay: createZergSecondHatcheryReplay(t),
			expected: map[string]int{
				"Hatchery": 2, // First completes, second is new legitimate expand
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buildOrders := extractBuildOrders(tt.replay, 10*time.Minute, false, false)

			if len(buildOrders) == 0 {
				t.Fatal("No build orders extracted")
			}

			var zergBuildOrder *BuildOrder
			for i := range buildOrders {
				if buildOrders[i].Race.Name == "Zerg" {
					zergBuildOrder = &buildOrders[i]
					break
				}
			}

			if zergBuildOrder == nil {
				t.Fatal("No Zerg build order found")
			}

			morphCounts := make(map[string]int)
			for _, entry := range zergBuildOrder.Entries {
				if entry.Action == "Morph" || entry.Action == "Build" {
					morphCounts[entry.Target]++
				}
			}

			for building, expectedCount := range tt.expected {
				if actualCount := morphCounts[building]; actualCount != expectedCount {
					t.Errorf("Expected %d %s, got %d", expectedCount, building, actualCount)
				}
			}
		})
	}
}

// Zerg Scenario 1: Drone spam clicking same building 3 times rapidly (should deduplicate to 1)
func createZergSpawnPoolSpamReplay(t *testing.T) *rep.Replay {
	commands := []repcmd.Cmd{
		&repcmd.BuildingMorphCmd{
			Base: &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeBuildingMorph},
			Unit: repcmd.UnitByID(0x8E), // Spawning Pool
		},
		&repcmd.BuildingMorphCmd{
			Base: &repcmd.Base{Frame: 110, PlayerID: 0, Type: repcmd.TypeBuildingMorph},
			Unit: repcmd.UnitByID(0x8E), // Spawning Pool
		},
		&repcmd.BuildingMorphCmd{
			Base: &repcmd.Base{Frame: 120, PlayerID: 0, Type: repcmd.TypeBuildingMorph},
			Unit: repcmd.UnitByID(0x8E), // Spawning Pool
		},
	}
	return createZergReplayWithCommands(commands)
}

// Zerg Scenario 2: Drone morphs, gets interrupted/blocked, retries within dedup window
func createZergInterruptedMorphReplay(t *testing.T) *rep.Replay {
	commands := []repcmd.Cmd{
		&repcmd.BuildingMorphCmd{
			Base: &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeBuildingMorph},
			Unit: repcmd.UnitByID(0x8E), // Spawning Pool
		},
		// Retry ~30 seconds later (still within deduplication window)
		&repcmd.BuildingMorphCmd{
			Base: &repcmd.Base{Frame: 800, PlayerID: 0, Type: repcmd.TypeBuildingMorph},
			Unit: repcmd.UnitByID(0x8E), // Spawning Pool
		},
	}
	return createZergReplayWithCommands(commands)
}

// Zerg Scenario 3: Two different buildings morphed legitimately
func createZergTwoDifferentMorphsReplay(t *testing.T) *rep.Replay {
	commands := []repcmd.Cmd{
		&repcmd.BuildingMorphCmd{
			Base: &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeBuildingMorph},
			Unit: repcmd.UnitByID(0x8E), // Spawning Pool
		},
		&repcmd.BuildingMorphCmd{
			Base: &repcmd.Base{Frame: 200, PlayerID: 0, Type: repcmd.TypeBuildingMorph},
			Unit: repcmd.UnitByID(0x95), // Extractor
		},
	}
	return createZergReplayWithCommands(commands)
}

// Zerg Scenario 4: Second hatchery after first has completed (~60 seconds build time)
func createZergSecondHatcheryReplay(t *testing.T) *rep.Replay {
	commands := []repcmd.Cmd{
		&repcmd.BuildingMorphCmd{
			Base: &repcmd.Base{Frame: 100, PlayerID: 0, Type: repcmd.TypeBuildingMorph},
			Unit: repcmd.UnitByID(0x83), // Hatchery
		},
		// ~62 seconds later (well past the ~45s dedup window), second hatchery
		&repcmd.BuildingMorphCmd{
			Base: &repcmd.Base{Frame: 1600, PlayerID: 0, Type: repcmd.TypeBuildingMorph},
			Unit: repcmd.UnitByID(0x83), // Hatchery
		},
	}
	return createZergReplayWithCommands(commands)
}
