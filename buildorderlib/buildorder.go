package buildorderlib

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/icza/screp/rep"
	"github.com/icza/screp/rep/repcmd"
	"github.com/icza/screp/rep/repcore"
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
	ExecutorTag repcmd.UnitTag
	Reasoning   string
}

// BuildOrder contains the extracted build order for a player
type BuildOrder struct {
	PlayerID   byte
	PlayerName string
	Race       *repcore.Race
	Entries    []BuildOrderEntry
}

// ExtractBuildOrdersOptions contains options for build order extraction
type ExtractBuildOrdersOptions struct {
	MaxTime      time.Duration
	Verbose      bool
	IncludeUnits bool // Include unit training commands
}

func ExtractBuildOrders(replay *rep.Replay, maxTime time.Duration, verbose bool) []BuildOrder {
	return ExtractBuildOrdersWithOptions(replay, ExtractBuildOrdersOptions{
		MaxTime:      maxTime,
		Verbose:      verbose,
		IncludeUnits: false,
	})
}

func ExtractBuildOrdersWithOptions(replay *rep.Replay, opts ExtractBuildOrdersOptions) []BuildOrder {
	buildOrders := make(map[byte]*BuildOrder)

	playerResearch := make(map[byte]map[string]repcore.Frame)
	playerUpgradeLevels := make(map[byte]map[string]int)
	playerSelectedWorker := make(map[byte]repcmd.UnitTag)
	terranPendingBuilds := make(map[byte]map[repcmd.UnitTag]map[string]repcore.Frame)
	protossBuildsPosition := make(map[byte]map[string][]repcore.Point)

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
	}

	maxFrames := repcore.Frame(opts.MaxTime.Seconds() * 23.8)

	for _, cmd := range replay.Commands.Cmds {
		base := cmd.BaseCmd()

		if base.Frame > maxFrames {
			continue
		}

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

		switch cmd := cmd.(type) {

		case *repcmd.SelectCmd:
			if bo.Race.Name == "Terran" && len(cmd.UnitTags) == 1 {
				playerSelectedWorker[base.PlayerID] = cmd.UnitTags[0]
			} else {
				delete(playerSelectedWorker, base.PlayerID)
			}

		case *repcmd.BuildCmd:
			entry.Action = "Build"
			entry.Target = cmd.Unit.Name
			entry.Location = &cmd.Pos
			entry.Reasoning = "Building command"

			shouldAdd := true
			if bo.Race.Name == "Terran" {
				if workerTag, hasSelectedWorker := playerSelectedWorker[base.PlayerID]; hasSelectedWorker {
					entry.ExecutorTag = workerTag

					if terranPendingBuilds[base.PlayerID][workerTag] == nil {
						terranPendingBuilds[base.PlayerID][workerTag] = make(map[string]repcore.Frame)
					}

					buildingName := cmd.Unit.Name

					if lastFrame, exists := terranPendingBuilds[base.PlayerID][workerTag][buildingName]; exists {
						timeSinceLastBuild := base.Frame - lastFrame
						deduplicationWindow := repcore.Frame(45 * 23.8)

						if timeSinceLastBuild < deduplicationWindow {
							shouldAdd = false

							for i := len(bo.Entries) - 1; i >= 0; i-- {
								if bo.Entries[i].Action == "Build" &&
									bo.Entries[i].Target == buildingName &&
									bo.Entries[i].ExecutorTag == workerTag &&
									bo.Entries[i].Frame == lastFrame {
									bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
									break
								}
							}

							shouldAdd = true
						}
					}

					if shouldAdd {
						terranPendingBuilds[base.PlayerID][workerTag][buildingName] = base.Frame
					}
				}
			} else if bo.Race.Name == "Protoss" {
				buildingName := cmd.Unit.Name

				buildingFootprints := map[string]struct{ width, height uint16 }{
					"Pylon":                {64, 64},
					"Gateway":              {96, 64},
					"Cybernetics Core":     {96, 64},
					"Robotics Facility":    {96, 64},
					"Observatory":          {64, 64},
					"Robotics Support Bay": {96, 64},
					"Assimilator":          {96, 96},
					"Forge":                {96, 64},
					"Photon Cannon":        {64, 64},
					"Citadel of Adun":      {96, 64},
					"Templar Archives":     {96, 64},
					"Nexus":                {128, 96},
				}

				buildingsOverlap := func(pos1, pos2 repcore.Point, footprint1, footprint2 struct{ width, height uint16 }) bool {
					rect1 := struct{ x1, y1, x2, y2 uint16 }{
						x1: pos1.X, y1: pos1.Y,
						x2: pos1.X + footprint1.width, y2: pos1.Y + footprint1.height,
					}
					rect2 := struct{ x1, y1, x2, y2 uint16 }{
						x1: pos2.X, y1: pos2.Y,
						x2: pos2.X + footprint2.width, y2: pos2.Y + footprint2.height,
					}

					return rect1.x1 < rect2.x2 && rect1.x2 > rect2.x1 &&
						rect1.y1 < rect2.y2 && rect1.y2 > rect2.y1
				}

				currentFootprint, exists := buildingFootprints[buildingName]
				if !exists {
					currentFootprint = struct{ width, height uint16 }{64, 64}
				}

				shouldAdd = true
				if positions, exists := protossBuildsPosition[base.PlayerID][buildingName]; exists {
					for i, prevPos := range positions {
						if buildingsOverlap(cmd.Pos, prevPos, currentFootprint, currentFootprint) {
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

							timeDiff := base.Frame - prevFrame
							spamThreshold := repcore.Frame(24)

							if timeDiff < spamThreshold {
								shouldAdd = false

								for j := len(bo.Entries) - 1; j >= 0; j-- {
									if bo.Entries[j].Action == "Build" &&
										bo.Entries[j].Target == buildingName &&
										bo.Entries[j].Location != nil &&
										buildingsOverlap(*bo.Entries[j].Location, prevPos, currentFootprint, currentFootprint) {
										bo.Entries = append(bo.Entries[:j], bo.Entries[j+1:]...)
										break
									}
								}

								protossBuildsPosition[base.PlayerID][buildingName][i] = cmd.Pos
								shouldAdd = true
								break
							}
						}
					}
				}

				if shouldAdd {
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
				if opts.Verbose {
					entry.Details = fmt.Sprintf("Order: %s, Position: (%d, %d)", cmd.Order.Name, cmd.Pos.X, cmd.Pos.Y)
				}
				bo.Entries = append(bo.Entries, entry)
			}

		case *repcmd.TrainCmd:
			if !opts.IncludeUnits {
				continue
			}
			entry.Action = "Train"
			entry.Target = cmd.Unit.Name
			entry.Reasoning = "Unit training command"
			if opts.Verbose {
				entry.Details = fmt.Sprintf("Unit ID: 0x%x", cmd.Unit.ID)
			}
			bo.Entries = append(bo.Entries, entry)

		case *repcmd.TechCmd:
			techName := cmd.Tech.Name

			if isUnitAbility(techName) {
				continue
			}

			if lastFrame, exists := playerResearch[base.PlayerID][techName]; exists {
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
			if opts.Verbose {
				entry.Details = fmt.Sprintf("Tech ID: 0x%x", cmd.Tech.ID)
			}

			playerResearch[base.PlayerID][techName] = base.Frame
			bo.Entries = append(bo.Entries, entry)

		case *repcmd.UpgradeCmd:
			upgradeName := cmd.Upgrade.Name

			multiLevelUpgrades := map[string]bool{
				"Terran Infantry Weapons": true, "Terran Vehicle Weapons": true, "Terran Ship Weapons": true,
				"Terran Infantry Armor": true, "Terran Vehicle Plating": true, "Terran Ship Plating": true,
				"Protoss Ground Weapons": true, "Protoss Air Weapons": true, "Protoss Plasma Shields": true,
				"Protoss Ground Armor": true, "Protoss Air Armor": true,
				"Zerg Melee Attacks": true, "Zerg Missile Attacks": true, "Zerg Flyer Attacks": true,
				"Zerg Carapace": true, "Zerg Flyer Carapace": true,
			}

			upgradeCompletionTime := repcore.Frame(1500)

			var shouldAdd = true
			var displayName = upgradeName

			if isMultiLevel := multiLevelUpgrades[upgradeName]; isMultiLevel {
				if playerUpgradeLevels[base.PlayerID] == nil {
					playerUpgradeLevels[base.PlayerID] = make(map[string]int)
				}

				if lastFrame, exists := playerResearch[base.PlayerID][upgradeName]; exists {
					timeSinceLastUpgrade := base.Frame - lastFrame
					if timeSinceLastUpgrade < upgradeCompletionTime {
						for i := len(bo.Entries) - 1; i >= 0; i-- {
							if bo.Entries[i].Action == "Upgrade" &&
								strings.HasPrefix(bo.Entries[i].Target, upgradeName) &&
								bo.Entries[i].Frame == lastFrame {
								bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
								break
							}
						}
					} else {
						playerUpgradeLevels[base.PlayerID][upgradeName]++
					}
				}

				level := playerUpgradeLevels[base.PlayerID][upgradeName] + 1
				if level <= 3 {
					displayName = fmt.Sprintf("%s +%d", upgradeName, level)
				}
			} else {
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
				if opts.Verbose {
					entry.Details = fmt.Sprintf("Upgrade ID: 0x%x", cmd.Upgrade.ID)
				}

				playerResearch[base.PlayerID][upgradeName] = base.Frame
				bo.Entries = append(bo.Entries, entry)
			}

		case *repcmd.BuildingMorphCmd:
			entry.Action = "Morph"
			entry.Target = cmd.Unit.Name
			if opts.Verbose {
				entry.Details = fmt.Sprintf("Unit ID: 0x%x", cmd.Unit.ID)
			}
			bo.Entries = append(bo.Entries, entry)

		case *repcmd.TargetedOrderCmd:
			if bo.Race.Name == "Terran" && cmd.Order.Name == "Move" {
				if workerTag, hasSelectedWorker := playerSelectedWorker[base.PlayerID]; hasSelectedWorker {
					if workerBuilds, exists := terranPendingBuilds[base.PlayerID][workerTag]; exists {
						for buildingName, buildFrame := range workerBuilds {
							timeSinceBuild := base.Frame - buildFrame
							if timeSinceBuild < repcore.Frame(10*23.8) {
								for i := len(bo.Entries) - 1; i >= 0; i-- {
									if bo.Entries[i].Action == "Build" &&
										bo.Entries[i].Target == buildingName &&
										bo.Entries[i].ExecutorTag == workerTag &&
										bo.Entries[i].Frame == buildFrame {
										bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
										break
									}
								}
								delete(workerBuilds, buildingName)
							}
						}
					}
				}
			}

		case *repcmd.GeneralCmd:
			if base.Type.Name == "Cancel Build" && bo.Race.Name == "Terran" {
				if workerTag, hasSelectedWorker := playerSelectedWorker[base.PlayerID]; hasSelectedWorker {
					if workerBuilds, exists := terranPendingBuilds[base.PlayerID][workerTag]; exists {
						var mostRecentBuilding string
						var mostRecentFrame repcore.Frame = 0

						for buildingName, buildFrame := range workerBuilds {
							if buildFrame > mostRecentFrame {
								mostRecentFrame = buildFrame
								mostRecentBuilding = buildingName
							}
						}

						if mostRecentBuilding != "" {
							for i := len(bo.Entries) - 1; i >= 0; i-- {
								if bo.Entries[i].Action == "Build" &&
									bo.Entries[i].Target == mostRecentBuilding &&
									bo.Entries[i].ExecutorTag == workerTag &&
									bo.Entries[i].Frame == mostRecentFrame {
									bo.Entries = append(bo.Entries[:i], bo.Entries[i+1:]...)
									break
								}
							}
							delete(workerBuilds, mostRecentBuilding)
						}
					}
				}
			}
		}
	}

	var result []BuildOrder
	for _, bo := range buildOrders {
		sort.Slice(bo.Entries, func(i, j int) bool {
			return bo.Entries[i].Frame < bo.Entries[j].Frame
		})

		result = append(result, *bo)
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].PlayerID < result[j].PlayerID
	})

	return result
}

func AddBuildingCountAnnotations(buildOrder *BuildOrder) {
	countedBuildings := map[string]bool{
		"Factory": true, "Barracks": true, "Command Center": true, "Starport": true,
		"Academy": true, "Armory": true, "Engineering Bay": true, "Science Facility": true,
		"Gateway": true, "Nexus": true, "Forge": true, "Cybernetics Core": true,
		"Robotics Facility": true, "Stargate": true, "Observatory": true, "Citadel of Adun": true,
		"Templar Archives": true, "Robotics Support Bay": true,
		"Hatchery": true, "Spawning Pool": true, "Evolution Chamber": true,
		"Hydralisk Den": true, "Spire": true, "Queens Nest": true, "Ultralisk Cavern": true,
		"Defiler Mound": true,
	}

	buildingCounts := make(map[string]int)

	buildingCounts["Command Center"] = 1
	buildingCounts["Nexus"] = 1
	buildingCounts["Hatchery"] = 1

	for i := range buildOrder.Entries {
		entry := &buildOrder.Entries[i]

		if entry.Action == "Build" && countedBuildings[entry.Target] {
			buildingCounts[entry.Target]++
			count := buildingCounts[entry.Target]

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

			entry.Target = fmt.Sprintf("%s (%s)", entry.Target, suffix)
		}
	}
}

func isUnitAbility(techName string) bool {
	unitAbilities := map[string]bool{
		"Cloak":    true,
		"Decloak":  true,
		"Stim":     true,
		"Burrow":   true,
		"Unburrow": true,
	}
	return unitAbilities[techName]
}

func FormatDuration(d time.Duration) string {
	minutes := int(d.Minutes())
	seconds := int(d.Seconds()) % 60
	return fmt.Sprintf("%d:%02d", minutes, seconds)
}
