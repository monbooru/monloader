package ptr

import (
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/monbooru/monwire/loader"
)

func ContribItemLabel(kind, tag, tag2 string, hash []byte) string {
	switch kind {
	case loader.ContribMappingAdd, loader.ContribMappingPetition:
		short := ""
		if len(hash) >= 4 {
			short = " @ " + hex.EncodeToString(hash[:4]) + ".."
		}
		return tag + short
	case loader.ContribSibling, loader.ContribSiblingPetition:
		return tag + " -> " + tag2
	default:
		return tag + " => " + tag2
	}
}

func ContribQueueLabel(kind, tag, tag2 string) string {
	switch kind {
	case loader.ContribMappingAdd:
		return "tag " + tag
	case loader.ContribMappingPetition:
		return "remove tag " + tag
	case loader.ContribSibling:
		return "alias " + tag + " -> " + tag2
	case loader.ContribSiblingPetition:
		return "remove alias " + tag + " -> " + tag2
	case loader.ContribParent:
		return "implies " + tag + " => " + tag2
	case loader.ContribParentPetition:
		return "remove implies " + tag + " => " + tag2
	}
	return tag
}

func ContribItemLink(base, kind, tag string, hash []byte) string {
	if base == "" {
		return ""
	}
	switch kind {
	case loader.ContribMappingAdd, loader.ContribMappingPetition:
		if len(hash) == 0 {
			return ""
		}
		return base + "/i/" + hex.EncodeToString(hash)
	default:
		if _, sub, hasNS := strings.Cut(tag, ":"); hasNS {
			tag = sub
		}
		name := strings.ReplaceAll(tag, " ", "_")
		if name == "" {
			return ""
		}
		return base + "/tags?q=" + url.QueryEscape(name)
	}
}
