package platform

import (
	"encoding/json"
	"path/filepath"
)

// Unknown image metadata must preserve every possible installation.
type macDiskImageProbe func(path string) (image bool, known bool)

func unknownMacDiskImage(string) (bool, bool) { return false, false }

func macDiskImageProbeFromJSON(data []byte) macDiskImageProbe {
	var info struct {
		Images *[]struct {
			Entities *[]struct {
				Mount string `json:"mount-point"`
			} `json:"system-entities"`
		} `json:"images"`
	}
	if len(data) > 8<<20 || json.Unmarshal(data, &info) != nil || info.Images == nil {
		return unknownMacDiskImage
	}
	var mounts []string
	for _, image := range *info.Images {
		if image.Entities == nil {
			return unknownMacDiskImage
		}
		for _, entity := range *image.Entities {
			if entity.Mount == "" {
				continue
			}
			if !filepath.IsAbs(entity.Mount) {
				return unknownMacDiskImage
			}
			mounts = append(mounts, entity.Mount)
		}
	}
	return func(path string) (bool, bool) {
		for _, mount := range mounts {
			if macWithin(mount, path) {
				return true, true
			}
		}
		return false, true
	}
}

func macHomeFromTrash(trash string) string {
	if filepath.Base(trash) == ".Trash" && filepath.IsAbs(trash) {
		return filepath.Dir(trash)
	}
	return ""
}
