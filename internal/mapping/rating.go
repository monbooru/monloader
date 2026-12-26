package mapping

import (
	"strings"

	"github.com/monbooru/monwire/booru"
)

func Stricter(a, b string) string {
	if booru.RatingRank(b) > booru.RatingRank(a) {
		return b
	}
	return a
}

// `s` is family dependent, so it stays out of this table.
var ratingWords = map[string]string{
	"general":      booru.RatingGeneral,
	"sensitive":    booru.RatingSensitive,
	"questionable": booru.RatingQuestionable,
	"explicit":     booru.RatingExplicit,
	"safe":         booru.RatingGeneral,
	"suggestive":   booru.RatingSensitive, // philomena and mangadex term for the sensitive tier
	"g":            booru.RatingGeneral,
	"q":            booru.RatingQuestionable,
	"e":            booru.RatingExplicit,
}

// An unrecognized value returns "": an unset rating is visible under
// every monbooru ceiling.
func mapRating(family, raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "s" {
		if family == FamilyDanbooru {
			return booru.RatingSensitive
		}
		return booru.RatingGeneral // e621, moebooru, gelbooru_v02, generic: s = safe
	}
	return ratingWords[v]
}

func philomenaRatingTag(tag string) bool {
	switch strings.ToLower(tag) {
	case "safe", "suggestive", "questionable", "explicit":
		return true
	}
	return false
}

// Returns the raw tag, so user and profile overrides still apply.
func philomenaRating(meta map[string]any) string {
	for _, t := range parseTagField(meta["tags"]) {
		if philomenaRatingTag(t) {
			return strings.ToLower(t)
		}
	}
	return ""
}
