package plugin

// GrantWords say what each grant lets a plugin do, for the dialog that asks.
var GrantWords = map[string]string{
	GrantRead:   "read the library",
	GrantWrite:  "edit tags and fields, move and rename files",
	GrantDelete: "delete images, tags and collections",
	GrantInfer:  "run models on your workers",
}

// EventWords say what each event tells a plugin.
var EventWords = map[string]string{
	EventImageAdded:          "images added",
	EventImageTags:           "tags changed on an image",
	EventImageChanged:        "an image's fields changed",
	EventImageMoved:          "files moved",
	EventImageReplaced:       "files replaced",
	EventImageMissing:        "files gone missing",
	EventImageFound:          "missing files found",
	EventImageDeleted:        "images deleted",
	EventCollectionCreated:   "collections created",
	EventCollectionRenamed:   "collections renamed",
	EventCollectionMembers:   "collections filled or emptied",
	EventCollectionDissolved: "collections dissolved",
	EventTagRenamed:          "tags renamed",
	EventTagMerged:           "tags merged",
	EventTagDeleted:          "tags deleted",
	EventTagAliased:          "aliases changed",
	EventTagImplied:          "implications changed",
	EventRelationChanged:     "relations changed",
}
