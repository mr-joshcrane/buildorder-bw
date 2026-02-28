package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/icza/screp/rep"
	"github.com/icza/screp/rep/repcmd"
	"github.com/icza/screp/rep/repcore"
	"github.com/icza/screp/repparser"
)

// BuildOrderEntry represents a single build order item
type BuildOrderEntry struct {
	Time        time.Duration
	Frame       repcore.Frame
	PlayerID    byte
	Action      string
	Target      string
	Location    *repcore.Point
	CommandType string
	Details     string
	ExecutorTag repcmd.UnitTag // Which unit (SCV/Drone/Probe) executed this command
	Reasoning   string         // Why this command was included (for debugging)
}

// BuildOrder contains the extracted build order for a player

type BuildOrder struct {
	PlayerID   byte
	PlayerName string
	Race       *repcore.Race
	Entries    []BuildOrderEntry
}

func main() {
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: %s [options] <replay_file>\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "Extracts build orders from StarCraft Brood War replay files.\n\n")
		fmt.Fprintf(os.Stderr, "Options:\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nArguments:\n")
		fmt.Fprintf(os.Stderr, "  replay_file    Path to the .rep replay file\n")
	}

	playerID := flag.Int("player", 0, "Player ID to extract build order for (0 = all players)")
	verbose := flag.Bool("verbose", false, "Show detailed command information")
	maxTime := flag.Duration("maxtime", 100*time.Minute, "Maximum time to analyze (e.g., 5m, 600s)")
	jsonlOutput := flag.String("jsonl", "", "Output build orders to JSONL file instead of console display")
	includeUnits := flag.Bool("units", false, "Include unit training commands (Marines, Vultures, etc.)")

	flag.Parse()

	args := flag.Args()
	if len(args) != 1 {
		flag.Usage()
		os.Exit(1)
	}

	replayFile := args[0]

	// Check if file exists
	if _, err := os.Stat(replayFile); os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "Error: File '%s' does not exist\n", replayFile)
		os.Exit(1)
	}

	// Parse the replay
	cfg := repparser.Config{
		Commands: true,
		MapData:  false,
	}

	fmt.Printf("Parsing replay: %s\n", replayFile)
	replay, err := repparser.ParseFileConfig(replayFile, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing replay: %v\n", err)
		os.Exit(2)
	}

	// Compute derived data (winner detection, etc.)
	replay.Compute()

	showReplaySummary(replay)

	// Extract build orders
	buildOrders := extractBuildOrders(replay, *maxTime, *verbose, *includeUnits)

	// Apply post-processing: add building count annotations
	for i := range buildOrders {
		addBuildingCountAnnotations(&buildOrders[i])
	}

	// Filter by player if specified
	if *playerID > 0 {
		var filtered []BuildOrder
		for _, bo := range buildOrders {
			if int(bo.PlayerID) == *playerID {
				filtered = append(filtered, bo)
				break
			}
		}
		buildOrders = filtered
	}

	// Output build orders
	if *jsonlOutput != "" {
		outputBuildOrdersJSONL(buildOrders, *jsonlOutput, replayFile, replay)
	} else {
		// Display build orders to console (default behavior)
		for _, buildOrder := range buildOrders {
			displayBuildOrder(buildOrder, *verbose)
		}
	}
}

func showReplaySummary(replay *rep.Replay) {
	fmt.Printf("\n=== Replay Summary ===\n")
	fmt.Printf("Map: %s\n", replay.Header.Map)
	fmt.Printf("Matchup: %s\n", replay.Header.Matchup())
	fmt.Printf("Duration: %s\n", replay.Header.Frames.String())

	fmt.Printf("\nPlayers:\n")
	for i, player := range replay.Header.Players {
		winner := ""
		if replay.Computed != nil && replay.Computed.WinnerTeam != 0 && player.Team == replay.Computed.WinnerTeam {
			winner = " [WINNER]"
		}
		fmt.Printf("  Player %d (ID: %d): %s (%s)%s\n", i+1, player.ID, player.Name, player.Race.Name, winner)
	}
	fmt.Println()
}

func extractBuildOrders(replay *rep.Replay, maxTime time.Duration, verbose bool, includeUnits bool) []BuildOrder {
	buildOrders := make(map[byte]*BuildOrder)

	// Track research/tech completion to implement business rules
	playerResearch := make(map[byte]map[string]repcore.Frame) // player -> tech name -> frame completed

	// Track upgrade levels for multi-level upgrades
	playerUpgradeLevels := make(map[byte]map[string]int) // player -> upgrade name -> current level

	// Track selected worker for Terran building deduplication
	playerSelectedWorker := make(map[byte]repcmd.UnitTag) // player -> currently selected worker

	// Track pending Terran builds for deduplication (worker -> building -> frame)
	terranPendingBuilds := make(map[byte]map[repcmd.UnitTag]map[string]repcore.Frame)

	// Track recent Protoss builds for deduplication (player -> building -> positions)
	protossBuildsPosition := make(map[byte]map[string][]repcore.Point)

	// Track pending Zerg morphs for deduplication (player -> building -> frame)
	zergPendingMorphs := make(map[byte]map[string]repcore.Frame)

	// Initialize build orders for all players
	for _, player := range replay.Header.Players {
		buildOrders[player.ID] = &BuildOrder{
			PlayerID:   player.ID,
			PlayerName: player.Name,
			Race:       player.Race,
			Entries:    []BuildOrderEntry{},
		}
		playerResearch[player.ID] = make(map[string]repcore.Frame)
		terranPendingBuilds[player.ID] = make(map[repcmd.UnitTag]map[string]repcore.Frame)
		protossBuildsPosition[player.ID] = make(map[string][]repcore.Point)
		zergPendingMorphs[player.ID] = make(map[string]repcore.Frame)
	}

	maxFrames := repcore.Frame(maxTime.Seconds() * 23.8) // ~23.8 frames per second in SC

	for _, cmd := range replay.Commands.Cmds {
		base := cmd.BaseCmd()

		// Skip if beyond max time
		if base.Frame > maxFrames {
			continue
		}

		// Skip if player not in build orders (shouldn't happen)
		bo, exists := buildOrders[base.PlayerID]
		if !exists {
			continue
		}

		entry := BuildOrderEntry{
			Time:        base.Frame.Duration(),
			Frame:       base.Frame,
			PlayerID:    base.PlayerID,
			CommandType: base.Type.Name,
		}

		// Process different command types for build order relevance
		switch cmd := cmd.(type) {

		case *repcmd.SelectCmd:
			// Track worker selection for Terran building deduplication
			if bo.Race.Name == "Terran" && len(cmd.UnitTags) == 1 {
				// Single unit selection - track if it's a worker (SCV)
				playerSelectedWorker[base.PlayerID] = cmd.UnitTags[0]
			} else {
				// Multiple selection or non-Terran - clear worker tracking
				delete(playerSelectedWorker, base.PlayerID)
			}

		case *repcmd.BuildCmd:
			entry.Action = "Build"
			entry.Target = cmd.Unit.Name
			entry.Location = &cmd.Pos
			entry.Reasoning = "Building command"

			// Terran building deduplication logic
			shouldAdd := true
			if bo.Race.Name == "Terran" {
				if workerTag, hasSelectedWorker := playerSelectedWorker[base.PlayerID]; hasSelectedWorker {
					entry.ExecutorTag = workerTag

					// Initialize worker builds if needed
					if terranPendingBuilds[base.PlayerID][workerTag] == nil {
						terranPendingBuilds[base.PlayerID][workerTag] = make(map[string]repcore.Frame)
					}

					buildingName := cmd.Unit.Name

					// Check for recent build of same building by same worker
					if lastFrame, exists := terranPendingBuilds[base.PlayerID][workerTag][buildingName]; exists {
						timeSinceLastBuild := base.Frame - lastFrame

						// Deduplication window: ~45 seconds (enough time for most buildings to complete)
						deduplicationWindow := repcore.Frame(45 * 23.8) // ~1071 frames

						if timeSinceLastBuild < deduplicationWindow {
							// Within deduplication window - replace previous entry
							shouldAdd = false

							// Remove the previous build entry
							for i := len(bo.Entries) - 1; i >= 0; i-- {
								if bo.Entries[i].Action == "Build" &&
									bo.Entries[i].Target == buildingName &&
									bo.Entries[i].ExecutorTag == workerTag &&
									bo.Entries[i].Frame == lastFrame {
									bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
									break
								}
							}

							// Add this current build (replacing the old one)
							shouldAdd = true
						}
					}

					if shouldAdd {
						// Track this build
						terranPendingBuilds[base.PlayerID][workerTag][buildingName] = base.Frame
					}
				}
			} else if bo.Race.Name == "Protoss" {
				// Protoss building deduplication - footprint based collision detection
				// Buildings cannot overlap, so check if building rectangles would collide
				buildingName := cmd.Unit.Name

				// Define building footprints in pixels (width x height)
				// Based on StarCraft building sizes: 1 tile = 32 pixels
				buildingFootprints := map[string]struct{ width, height uint16 }{
					"Pylon":                {64, 64},  // 2x2 tiles
					"Gateway":              {96, 64},  // 3x2 tiles
					"Cybernetics Core":     {96, 64},  // 3x2 tiles
					"Robotics Facility":    {96, 64},  // 3x2 tiles
					"Observatory":          {64, 64},  // 2x2 tiles
					"Robotics Support Bay": {96, 64},  // 3x2 tiles
					"Assimilator":          {96, 96},  // 3x3 tiles
					"Forge":                {96, 64},  // 3x2 tiles
					"Photon Cannon":        {64, 64},  // 2x2 tiles
					"Citadel of Adun":      {96, 64},  // 3x2 tiles
					"Templar Archives":     {96, 64},  // 3x2 tiles
					"Nexus":                {128, 96}, // 4x3 tiles
				}

				// Track positions with frames for better deduplication
				type buildInfo struct {
					pos   repcore.Point
					frame repcore.Frame
				}

				// Helper function to check if two building rectangles overlap
				buildingsOverlap := func(pos1, pos2 repcore.Point, footprint1, footprint2 struct{ width, height uint16 }) bool {
					// Building rectangles: top-left corner at position, extending width x height
					rect1 := struct{ x1, y1, x2, y2 uint16 }{
						x1: pos1.X, y1: pos1.Y,
						x2: pos1.X + footprint1.width, y2: pos1.Y + footprint1.height,
					}
					rect2 := struct{ x1, y1, x2, y2 uint16 }{
						x1: pos2.X, y1: pos2.Y,
						x2: pos2.X + footprint2.width, y2: pos2.Y + footprint2.height,
					}

					// Check if rectangles overlap (not just touch)
					return rect1.x1 < rect2.x2 && rect1.x2 > rect2.x1 &&
						rect1.y1 < rect2.y2 && rect1.y2 > rect2.y1
				}

				// Get footprint for current building
				currentFootprint, exists := buildingFootprints[buildingName]
				if !exists {
					// Unknown building, use default 2x2 footprint
					currentFootprint = struct{ width, height uint16 }{64, 64}
				}

				// Check if this building's footprint conflicts with recent builds of same type
				shouldAdd = true
				if positions, exists := protossBuildsPosition[base.PlayerID][buildingName]; exists {
					for i, prevPos := range positions {
						// Check if building footprints would overlap
						if buildingsOverlap(cmd.Pos, prevPos, currentFootprint, currentFootprint) {
							// Find the corresponding build entry to check timing
							var prevFrame repcore.Frame
							for j := len(bo.Entries) - 1; j >= 0; j-- {
								if bo.Entries[j].Action == "Build" &&
									bo.Entries[j].Target == buildingName &&
									bo.Entries[j].Location != nil &&
									buildingsOverlap(*bo.Entries[j].Location, prevPos, currentFootprint, currentFootprint) {
									prevFrame = bo.Entries[j].Frame
									break
								}
							}

							// Check time gap - if very close in time, it's spam
							timeDiff := base.Frame - prevFrame
							spamThreshold := repcore.Frame(24) // ~1 second at 23.8 fps

							if timeDiff < spamThreshold {
								// Very close timing = spam, replace the previous build
								shouldAdd = false

								// Remove the previous build entry
								for j := len(bo.Entries) - 1; j >= 0; j-- {
									if bo.Entries[j].Action == "Build" &&
										bo.Entries[j].Target == buildingName &&
										bo.Entries[j].Location != nil &&
										buildingsOverlap(*bo.Entries[j].Location, prevPos, currentFootprint, currentFootprint) {
										bo.Entries = append(bo.Entries[:j], bo.Entries[j+1:]...)
										break
									}
								}

								// Replace the position in the tracking array
								protossBuildsPosition[base.PlayerID][buildingName][i] = cmd.Pos

								// Add this current build (replacing the old one)
								shouldAdd = true
								break
							}
						}
					}
				}

				if shouldAdd {
					// Track this build position
					if protossBuildsPosition[base.PlayerID][buildingName] == nil {
						protossBuildsPosition[base.PlayerID][buildingName] = []repcore.Point{}
					}
					protossBuildsPosition[base.PlayerID][buildingName] = append(
						protossBuildsPosition[base.PlayerID][buildingName],
						cmd.Pos,
					)
				}
			}

			if shouldAdd {
				if verbose {
					entry.Details = fmt.Sprintf("Order: %s, Position: (%d, %d)", cmd.Order.Name, cmd.Pos.X, cmd.Pos.Y)
				}
				bo.Entries = append(bo.Entries, entry)
			}

		case *repcmd.TrainCmd:
			// Include unit training only if --units flag is set
			if !includeUnits {
				continue
			}
			entry.Action = "Train"
			entry.Target = cmd.Unit.Name
			entry.Reasoning = "Unit training command"
			if verbose {
				entry.Details = fmt.Sprintf("Unit ID: 0x%x", cmd.Unit.ID)
			}
			bo.Entries = append(bo.Entries, entry)

		case *repcmd.TechCmd:
			techName := cmd.Tech.Name

			// Distinguish between actual research and unit abilities
			if isUnitAbility(techName) {
				// Skip unit abilities like individual tank siege, cloak, stim, etc.
				continue
			}

			// Apply business rule: Only keep the LAST research command for each tech
			// (if previous attempts succeeded, subsequent ones would be impossible)
			if lastFrame, exists := playerResearch[base.PlayerID][techName]; exists {
				// Replace the previous entry with this one (keep the last)
				for i := len(bo.Entries) - 1; i >= 0; i-- {
					if bo.Entries[i].Action == "Research" &&
						bo.Entries[i].Target == techName &&
						bo.Entries[i].Frame == lastFrame {
						bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
						break
					}
				}
			}

			entry.Action = "Research"
			entry.Target = techName
			entry.Reasoning = "Research command"
			if verbose {
				entry.Details = fmt.Sprintf("Tech ID: 0x%x", cmd.Tech.ID)
			}

			playerResearch[base.PlayerID][techName] = base.Frame
			bo.Entries = append(bo.Entries, entry)

		case *repcmd.UpgradeCmd:
			upgradeName := cmd.Upgrade.Name

			// Multi-level upgrades that can have +1, +2, +3 levels
			multiLevelUpgrades := map[string]bool{
				"Terran Infantry Weapons": true, "Terran Vehicle Weapons +1": true, "Terran Ship Weapons": true,
				"Terran Infantry Armor": true, "Terran Vehicle Plating": true, "Terran Ship Plating": true,
				"Protoss Ground Weapons": true, "Protoss Air Weapons": true, "Protoss Plasma Shields": true,
				"Protoss Ground Armor": true, "Protoss Air Armor": true,
				"Zerg Melee Attacks": true, "Zerg Missile Attacks": true, "Zerg Flyer Attacks": true,
				"Zerg Carapace": true, "Zerg Flyer Carapace": true,
			}

			// Upgrade research time is typically 60-90 seconds (convert to frames: ~1400-2100 frames)
			upgradeCompletionTime := repcore.Frame(1500) // ~63 seconds on fastest speed

			var shouldAdd = true
			var displayName = upgradeName

			if isMultiLevel := multiLevelUpgrades[upgradeName]; isMultiLevel {
				// Initialize upgrade level counter for this player if not exists
				if playerUpgradeLevels[base.PlayerID] == nil {
					playerUpgradeLevels[base.PlayerID] = make(map[string]int)
				}

				// For multi-level upgrades, only deduplicate if it's within the completion time
				if lastFrame, exists := playerResearch[base.PlayerID][upgradeName]; exists {
					timeSinceLastUpgrade := base.Frame - lastFrame
					if timeSinceLastUpgrade < upgradeCompletionTime {
						// Too soon - this is likely a duplicate command, replace the previous one
						for i := len(bo.Entries) - 1; i >= 0; i-- {
							if bo.Entries[i].Action == "Upgrade" &&
								strings.HasPrefix(bo.Entries[i].Target, upgradeName) &&
								bo.Entries[i].Frame == lastFrame {
								bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
								break
							}
						}
					} else {
						// Enough time has passed, increment the level
						playerUpgradeLevels[base.PlayerID][upgradeName]++
					}
				}

				// Add level indicator to display name
				level := playerUpgradeLevels[base.PlayerID][upgradeName] + 1
				if level <= 3 {
					displayName = fmt.Sprintf("%s +%d", upgradeName, level)
				}
			} else {
				// For single-level upgrades, always deduplicate duplicates
				if lastFrame, exists := playerResearch[base.PlayerID][upgradeName]; exists {
					for i := len(bo.Entries) - 1; i >= 0; i-- {
						if bo.Entries[i].Action == "Upgrade" &&
							bo.Entries[i].Target == upgradeName &&
							bo.Entries[i].Frame == lastFrame {
							bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
							break
						}
					}
				}
			}

			if shouldAdd {
				entry.Action = "Upgrade"
				entry.Target = displayName
				entry.Reasoning = "Upgrade command"
				if verbose {
					entry.Details = fmt.Sprintf("Upgrade ID: 0x%x", cmd.Upgrade.ID)
				}

				playerResearch[base.PlayerID][upgradeName] = base.Frame
				bo.Entries = append(bo.Entries, entry)
			}

		case *repcmd.BuildingMorphCmd:
			entry.Action = "Morph"
			entry.Target = cmd.Unit.Name
			if verbose {
				entry.Details = fmt.Sprintf("Unit ID: 0x%x", cmd.Unit.ID)
			}

			// Zerg morph deduplication: same logic as Terran - 45s window
			morphShouldAdd := true
			buildingName := cmd.Unit.Name
			if lastFrame, exists := zergPendingMorphs[base.PlayerID][buildingName]; exists {
				timeSinceLastMorph := base.Frame - lastFrame
				deduplicationWindow := repcore.Frame(45 * 23.8) // ~1071 frames
				if timeSinceLastMorph < deduplicationWindow {
					// Within window - remove old entry and replace with this one
					for i := len(bo.Entries) - 1; i >= 0; i-- {
						if bo.Entries[i].Action == "Morph" &&
							bo.Entries[i].Target == buildingName &&
							bo.Entries[i].Frame == lastFrame {
							bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
							break
						}
					}
				}
			}
			if morphShouldAdd {
				zergPendingMorphs[base.PlayerID][buildingName] = base.Frame
				bo.Entries = append(bo.Entries, entry)
			}

		case *repcmd.LandCmd:
			// Skip
		case *repcmd.LiftOffCmd:
			// Skip
		case *repcmd.RightClickCmd:
			// Skip right click commands for now

		case *repcmd.TargetedOrderCmd:
			// Handle move commands that cancel Terran builds
			if bo.Race.Name == "Terran" && cmd.Order.Name == "Move" {
				if workerTag, hasSelectedWorker := playerSelectedWorker[base.PlayerID]; hasSelectedWorker {
					// Move command cancels any pending builds by this worker
					// Remove all pending builds for this worker that haven't completed yet
					if workerBuilds, exists := terranPendingBuilds[base.PlayerID][workerTag]; exists {
						for buildingName, buildFrame := range workerBuilds {
							// If build is recent (within ~10 seconds), it was likely cancelled
							timeSinceBuild := base.Frame - buildFrame
							if timeSinceBuild < repcore.Frame(10*23.8) { // ~238 frames (10 seconds)
								// Remove the build entry from the build order
								for i := len(bo.Entries) - 1; i >= 0; i-- {
									if bo.Entries[i].Action == "Build" &&
										bo.Entries[i].Target == buildingName &&
										bo.Entries[i].ExecutorTag == workerTag &&
										bo.Entries[i].Frame == buildFrame {
										bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
										break
									}
								}
								// Remove from pending builds
								delete(workerBuilds, buildingName)
							}
						}
					}
				}
			}

		case *repcmd.GeneralCmd:
			// Handle explicit cancel build commands
			if base.Type.Name == "Cancel Build" && bo.Race.Name == "Terran" {
				if workerTag, hasSelectedWorker := playerSelectedWorker[base.PlayerID]; hasSelectedWorker {
					// Cancel build command - remove most recent pending build by this worker
					if workerBuilds, exists := terranPendingBuilds[base.PlayerID][workerTag]; exists {
						var mostRecentBuilding string
						var mostRecentFrame repcore.Frame = 0

						// Find most recent build
						for buildingName, buildFrame := range workerBuilds {
							if buildFrame > mostRecentFrame {
								mostRecentFrame = buildFrame
								mostRecentBuilding = buildingName
							}
						}

						if mostRecentBuilding != "" {
							// Remove the build entry from the build order
							for i := len(bo.Entries) - 1; i >= 0; i-- {
								if bo.Entries[i].Action == "Build" &&
									bo.Entries[i].Target == mostRecentBuilding &&
									bo.Entries[i].ExecutorTag == workerTag &&
									bo.Entries[i].Frame == mostRecentFrame {
									bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
									break
								}
							}
							// Remove from pending builds
							delete(workerBuilds, mostRecentBuilding)
						}
					}
				}
			}
		}
	}

	// Skip worker training generation for now - just focus on buildings and research

	// Convert map to slice and sort entries by time
	var result []BuildOrder
	for _, bo := range buildOrders {
		sort.Slice(bo.Entries, func(i, j int) bool {
			return bo.Entries[i].Frame < bo.Entries[j].Frame
		})

		// Don't add annotations here - let callers decide what post-processing to apply

		// Include all players (even with 0 entries for proper testing)
		result = append(result, *bo)
	}

	// Sort build orders by player ID
	sort.Slice(result, func(i, j int) bool {
		return result[i].PlayerID < result[j].PlayerID
	})

	return result
}

func displayBuildOrder(buildOrder BuildOrder, verbose bool) {
	fmt.Printf("=== Build Order: Player %d - %s (%s) ===\n",
		buildOrder.PlayerID, buildOrder.PlayerName, buildOrder.Race.Name)

	if len(buildOrder.Entries) == 0 {
		fmt.Println("No build order entries found.")
		fmt.Println()
		return
	}

	fmt.Printf("%-8s %-10s %-25s", "Time", "Action", "Target")
	if verbose {
		fmt.Printf(" %-40s", "Details")
	}
	fmt.Println()

	fmt.Printf("%-8s %-10s %-25s", "--------", "----------", "-------------------------")
	if verbose {
		fmt.Printf(" %-40s", "----------------------------------------")
	}
	fmt.Println()

	for _, entry := range buildOrder.Entries {
		timeStr := formatDuration(entry.Time)
		fmt.Printf("%-8s %-10s %-25s", timeStr, entry.Action, entry.Target)
		if verbose && entry.Details != "" {
			fmt.Printf(" %s", entry.Details)
		}
		fmt.Println()
	}

	fmt.Printf("\nTotal build order entries: %d\n\n", len(buildOrder.Entries))
}

func formatDuration(d time.Duration) string {
	minutes := int(d.Minutes())
	seconds := int(d.Seconds()) % 60
	return fmt.Sprintf("%d:%02d", minutes, seconds)
}

func isResourceUnit(unitID uint16) bool {
	switch unitID {
	case repcmd.UnitIDMineralField1, repcmd.UnitIDMineralField2, repcmd.UnitIDMineralField3:
		return true
	case repcmd.UnitIDVespeneGeyser, repcmd.UnitIDRefinery, repcmd.UnitIDExtractor, repcmd.UnitIDAssimilator:
		return true
	}
	return false
}

func isBuildOrder(orderID byte) bool {
	switch orderID {
	case repcmd.OrderIDPlaceProtossBuilding:
		return true
		// Add other relevant build orders as needed
	}
	return false
}

// isWorkerUnit checks if a unit is a worker (SCV, Drone, Probe)
func isWorkerUnit(unitID uint16) bool {
	switch unitID {
	case 0x07, 0x29, 0x40: // SCV, Drone, Probe
		return true
	}
	return false
}

// isWorkerUnitByName checks if a unit name is a worker
func isWorkerUnitByName(unitName string) bool {
	switch unitName {
	case "SCV", "Drone", "Probe":
		return true
	}
	return false
}

// isUnitAbility checks if a tech name represents a unit ability rather than actual research
func isUnitAbility(techName string) bool {
	unitAbilities := map[string]bool{
		// Note: "Tank Siege Mode" is research tech, not individual unit ability
		"Cloak":    true, // Units cloaking
		"Decloak":  true, // Units decloaking
		"Stim":     true, // Marines/Firebats stimming
		"Burrow":   true, // Zerg units burrowing
		"Unburrow": true, // Zerg units unburrowing
		// Add more unit abilities as needed
	}
	return unitAbilities[techName]
}

// addBuildingCountAnnotations adds cardinal numbers (1st, 2nd, 3rd, etc.) to key buildings
func addBuildingCountAnnotations(buildOrder *BuildOrder) {
	// Buildings that should have count indicators (key production/tech buildings only)
	countedBuildings := map[string]bool{
		// Terran - Key production and tech buildings
		"Factory": true, "Barracks": true, "Command Center": true, "Starport": true,
		"Academy": true, "Armory": true, "Engineering Bay": true, "Science Facility": true,

		// Protoss - Key production and tech buildings
		"Gateway": true, "Nexus": true, "Forge": true, "Cybernetics Core": true,
		"Robotics Facility": true, "Stargate": true, "Observatory": true, "Citadel of Adun": true,
		"Templar Archives": true, "Robotics Support Bay": true,

		// Zerg - Key production and tech buildings
		"Hatchery": true, "Spawning Pool": true, "Evolution Chamber": true,
		"Hydralisk Den": true, "Spire": true, "Queens Nest": true, "Ultralisk Cavern": true,
		"Defiler Mound": true,

		// Note: Supply buildings (Supply Depot, Pylon, Overlord) and defensive structures
		// (Bunker, Photon Cannon, Creep Colony, etc.) are intentionally excluded
	}

	// Track building counts for this player
	buildingCounts := make(map[string]int)

	// Initialize starting building counts (players start with 1 of these)
	buildingCounts["Command Center"] = 1 // Terran starts with 1
	buildingCounts["Nexus"] = 1          // Protoss starts with 1
	buildingCounts["Hatchery"] = 1       // Zerg starts with 1

	// Process each build order entry
	for i := range buildOrder.Entries {
		entry := &buildOrder.Entries[i]

		// Only process Build actions for counted buildings
		if entry.Action == "Build" && countedBuildings[entry.Target] {
			// Increment count and add ordinal indicator
			buildingCounts[entry.Target]++
			count := buildingCounts[entry.Target]

			// Add ordinal suffix
			var suffix string
			switch count {
			case 1:
				suffix = "1st"
			case 2:
				suffix = "2nd"
			case 3:
				suffix = "3rd"
			default:
				suffix = fmt.Sprintf("%dth", count)
			}

			// Update the target name with count annotation
			entry.Target = fmt.Sprintf("%s (%s)", entry.Target, suffix)
		}
	}
}

// JSONL output structure compatible with existing clustering code
type FeatureRow struct {
	ReplayFile         string    `json:"replay_file"`
	Map                string    `json:"map"`
	Matchup            string    `json:"matchup"`
	PlayerID           byte      `json:"player_id"`
	PlayerName         string    `json:"player_name"`
	Race               string    `json:"race"`
	OpponentPlayerID   byte      `json:"opponent_player_id,omitempty"`
	OpponentPlayerName string    `json:"opponent_player_name,omitempty"`
	OpponentRace       string    `json:"opponent_race,omitempty"`
	DurationFrames     int       `json:"duration_frames"`
	DurationSec        float64   `json:"duration_sec"`
	TokenSeq           []string  `json:"token_seq"`
	MilestonesSec      []float64 `json:"milestones_sec"`
}

// outputBuildOrdersJSONL outputs build orders in JSONL format compatible with clustering code
func outputBuildOrdersJSONL(buildOrders []BuildOrder, filename string, replayPath string, replay *rep.Replay) {
	file, err := os.OpenFile(filename, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error opening JSONL file for append: %v\n", err)
		return
	}
	defer file.Close()

	// Create opponent mapping for 1v1 games
	oppMapID := map[byte]byte{}
	oppMapName := map[byte]string{}
	oppMapRace := map[byte]string{}

	if len(buildOrders) == 2 {
		a, b := buildOrders[0], buildOrders[1]
		oppMapID[a.PlayerID] = b.PlayerID
		oppMapID[b.PlayerID] = a.PlayerID
		oppMapName[a.PlayerID] = b.PlayerName
		oppMapName[b.PlayerID] = a.PlayerName
		oppMapRace[a.PlayerID] = strings.ToUpper(string(b.Race.Name[0]))
		oppMapRace[b.PlayerID] = strings.ToUpper(string(a.Race.Name[0]))
	}

	for _, buildOrder := range buildOrders {
		// Extract token sequence and timing
		tokenSeq := make([]string, len(buildOrder.Entries))
		milestonesSec := make([]float64, len(buildOrder.Entries))

		for i, entry := range buildOrder.Entries {
			tokenSeq[i] = entry.Target
			milestonesSec[i] = entry.Time.Seconds()
		}

		featureRow := FeatureRow{
			ReplayFile:         filepath.Base(replayPath),
			Map:                replay.Header.Map,
			Matchup:            replay.Header.Matchup(),
			PlayerID:           buildOrder.PlayerID,
			PlayerName:         buildOrder.PlayerName,
			Race:               buildOrder.Race.Name,
			OpponentPlayerID:   oppMapID[buildOrder.PlayerID],
			OpponentPlayerName: oppMapName[buildOrder.PlayerID],
			OpponentRace:       oppMapRace[buildOrder.PlayerID],
			DurationFrames:     int(replay.Header.Frames),
			DurationSec:        replay.Header.Frames.Duration().Seconds(),
			TokenSeq:           tokenSeq,
			MilestonesSec:      milestonesSec,
		}

		jsonData, err := json.Marshal(featureRow)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error marshaling JSON: %v\n", err)
			continue
		}

		file.Write(jsonData)
		file.Write([]byte("\n"))
	}

	fmt.Fprintf(os.Stderr, "JSONL output appended to: %s\n", filename)
}
