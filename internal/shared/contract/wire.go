package contract

type JobAccepted struct {
	JobID int64 `json:"job_id"`
}

type ImageJobRequest struct {
	ImageID int64  `json:"image_id"`
	Gallery string `json:"gallery"`
	URL     string `json:"url"`
}

type LookupRequest struct {
	ImageID    int64  `json:"image_id"`
	Gallery    string `json:"gallery"`
	Backend    string `json:"backend"`
	MD5        string `json:"md5"`
	SHA256     string `json:"sha256"`
	Background bool   `json:"background"`
	Budgeted   bool   `json:"budgeted"`
}

type Gallery struct {
	Name   string `json:"name"`
	Images int    `json:"images"`
	Tags   int    `json:"tags"`
	Active bool   `json:"active"`
}

// One folder of a listing. Images counts every subfolder's too, and a
// folder holding only subfolders is still listed; Folders is how many
// subfolders it has, so 0 is a leaf.
type Folder struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Images  int    `json:"images"`
	Folders int    `json:"folders"`
}

// A folder listing is one level a page at a time: a {hash:4} layout holds
// tens of thousands of folders.
const (
	FolderPageSize    = 500
	FolderSearchLimit = 10
	FolderSearchMax   = 100
)

// A tag matching a word as typed, named as it would be typed back: under
// the category typed, else with its category unless general. Alias is the
// alias it was found through, when the word matched that and not the tag.
type TagSuggestion struct {
	Name       string `json:"name"`
	Category   string `json:"category"`
	Color      string `json:"color"`
	UsageCount int    `json:"usage_count"`
	Alias      string `json:"alias,omitempty"`
}

const (
	TagSuggestLimit = 10
	TagSuggestMax   = 50
)

type GalleryRename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type PTRLookupImage struct {
	ImageID int64  `json:"image_id"`
	SHA256  string `json:"sha256"`
}

type PTRLookupRequest struct {
	Images    []PTRLookupImage `json:"images"`
	Gallery   string           `json:"gallery"`
	Scheduled bool             `json:"scheduled"`
}

type PTRLookupResponse struct {
	Index              uint64              `json:"index"`
	Results            map[string][]string `json:"results"`
	WithheldTags       map[string][]string `json:"withheld_tags,omitempty"`
	WithheldCategories []string            `json:"withheld_categories,omitempty"`
}

type PTRTagsRequest struct {
	Tags []string `json:"tags"`
}

type PTRTagInfo struct {
	Known        bool     `json:"known"`
	Ideal        string   `json:"ideal,omitempty"`
	Aliases      []string `json:"aliases,omitempty"`
	Implications []string `json:"implications,omitempty"`
	ImpliedBy    []string `json:"implied_by,omitempty"`
}

type PTRTagsResponse struct {
	Results map[string]PTRTagInfo `json:"results"`
}

type PTRCluster struct {
	Ideal        string   `json:"ideal"`
	Matched      []string `json:"matched"`
	Aliases      int      `json:"aliases"`
	Implications int      `json:"implications"`
	ImpliedBy    int      `json:"implied_by"`
}

type PTRSearchResponse struct {
	Clusters  []PTRCluster `json:"clusters"`
	Truncated bool         `json:"truncated"`
}

type ContribPreviewRequest struct {
	SHA256  string   `json:"sha256"`
	Tags    []string `json:"tags"`
	Implied []string `json:"implied"`
}

type ContribToAdd struct {
	Tag        string `json:"tag"`
	PTR        string `json:"ptr"`
	Status     string `json:"status"`
	Note       string `json:"note,omitempty"`
	UnknownTag bool   `json:"unknown_tag,omitempty"`
}

type ContribPTROnly struct {
	Tag          string `json:"tag"`
	PTR          string `json:"ptr"`
	Petitionable bool   `json:"petitionable"`
}

type ContribPreviewResponse struct {
	Provisional bool             `json:"provisional"`
	ToAdd       []ContribToAdd   `json:"to_add"`
	PTROnly     []ContribPTROnly `json:"ptr_only"`
}

type ContribItem struct {
	Kind   string `json:"kind"`
	SHA256 string `json:"sha256,omitempty"`
	Tag    string `json:"tag,omitempty"`
	Bad    string `json:"bad,omitempty"`
	Good   string `json:"good,omitempty"`
	Child  string `json:"child,omitempty"`
	Parent string `json:"parent,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Commit is true when absent.
type ContribRequest struct {
	Commit *bool         `json:"commit,omitempty"`
	Origin string        `json:"origin"`
	Items  []ContribItem `json:"items"`
}

type ContribResult struct {
	Kind   string `json:"kind"`
	Result string `json:"result"`
	Note   string `json:"note,omitempty"`
}

type ContribResponse struct {
	Results []ContribResult `json:"results"`
	JobID   int64           `json:"job_id,omitempty"`
}

type PairPreviewRequest struct {
	Kind string `json:"kind"`
	A    string `json:"a"`
	B    string `json:"b"`
}

type PairPreviewResponse struct {
	APtr        string `json:"a_ptr"`
	BPtr        string `json:"b_ptr"`
	Direction   string `json:"direction"`
	Note        string `json:"note,omitempty"`
	Provisional bool   `json:"provisional"`
}

// Body is the plain-text fallback for BodyHTML, which monbooru converts.
type NoteBox struct {
	X        int    `json:"x"`
	Y        int    `json:"y"`
	W        int    `json:"w"`
	H        int    `json:"h"`
	Body     string `json:"body"`
	BodyHTML string `json:"body_html,omitempty"`
}

type PostFields struct {
	Tags                 []string `json:"tags"`
	Source               string   `json:"source"`
	PostID               string   `json:"post_id,omitempty"`
	URL                  string   `json:"url"`
	Commentary           string   `json:"commentary,omitempty"`
	CommentaryTranslated string   `json:"commentary_translated,omitempty"`
	// The same two bodies in the source's markup, which monbooru converts
	// and prefers over the plain fields.
	CommentaryDText           string    `json:"commentary_dtext,omitempty"`
	CommentaryTranslatedDText string    `json:"commentary_translated_dtext,omitempty"`
	Original                  string    `json:"original,omitempty"`
	ParentURL                 string    `json:"parent_url,omitempty"`
	Notes                     []NoteBox `json:"notes,omitempty"`
	// What the post says about the file it serves.
	PostWidth  int    `json:"post_width,omitempty"`
	PostHeight int    `json:"post_height,omitempty"`
	PostSize   int64  `json:"post_size,omitempty"`
	PostExt    string `json:"post_ext,omitempty"`
	// Categories left out of Tags by choice: not listing their tags says
	// nothing about the post.
	WithheldCategories []string `json:"withheld_categories,omitempty"`
	// The same for single tags the post still lists.
	WithheldTags []string `json:"withheld_tags,omitempty"`
}

type TagName struct {
	Tag      string `json:"tag"`
	Category string `json:"category"`
}

type TagRulesRequest struct {
	Names []TagName `json:"names"`
}

type TagRule struct {
	Site     string `json:"site"`
	Rule     string `json:"rule"`
	Target   string `json:"target,omitempty"`
	RuleKey  string `json:"rule_key,omitempty"`
	RuleList string `json:"rule_list,omitempty"`
	// The set whose rule, skip or category drop it is, when a set's.
	RuleSet       string `json:"rule_set,omitempty"`
	BlacklistSet  string `json:"blacklist_set,omitempty"`
	CategorySet   string `json:"category_set,omitempty"`
	Blacklist     string `json:"blacklist,omitempty"`
	BlacklistLine string `json:"blacklist_line,omitempty"`
	// The line's other tokens: empty when the line names the tag alone,
	// absent when no line skips it.
	BlacklistCondition *string  `json:"blacklist_condition,omitempty"`
	MappedFrom         []string `json:"mapped_from,omitempty"`
	RenamedFrom        []string `json:"renamed_from,omitempty"`
	// The same, from the rules for all sites the site's own leave alone.
	RenamedFromGlobal []string `json:"renamed_from_global,omitempty"`
	// Whether the tag, as the site sends it, survives the category drop.
	Kept    bool   `json:"kept"`
	Kind    string `json:"kind"`
	Builtin bool   `json:"builtin,omitempty"`
}

type TagRules struct {
	Tag          string    `json:"tag"`
	Category     string    `json:"category"`
	CategoryKept bool      `json:"category_kept"`
	Sites        []TagRule `json:"sites"`
}

type TagRulesBatch struct {
	Results []TagRules `json:"results"`
}

// TaggerRule is a rule set's rule for an auto-tagger's label, as
// monbooru's label rules spell it: Category empty is a drop.
type TaggerRule struct {
	Set      string `json:"set"`
	Tagger   string `json:"tagger"`
	Label    string `json:"label"`
	Category string `json:"category,omitempty"`
	Name     string `json:"name,omitempty"`
}

// TaggerRules come in the sets' order: the first rule for a label applies.
type TaggerRules struct {
	Rules []TaggerRule `json:"rules"`
}

type EnrichRequest struct {
	PostFields
	SourceMD5  string  `json:"source_md5,omitempty"`
	Verify     bool    `json:"verify"`
	Similarity float64 `json:"similarity,omitempty"`
}

// On a push, Tags, Notes, WithheldCategories and WithheldTags travel as JSON. So
// does client_tags, a sender's own tags, attributed to via rather than the
// source so a refetch of that source does not read them as dropped.
const (
	FieldFile                      = "file"
	FieldTags                      = "tags"
	FieldClientTags                = "client_tags"
	FieldVia                       = "via"
	FieldFolder                    = "folder"
	FieldSource                    = "source"
	FieldPostID                    = "post_id"
	FieldURL                       = "url"
	FieldCommentary                = "commentary"
	FieldCommentaryTranslated      = "commentary_translated"
	FieldCommentaryDText           = "commentary_dtext"
	FieldCommentaryTranslatedDText = "commentary_translated_dtext"
	FieldOriginal                  = "original"
	FieldParentURL                 = "parent_url"
	FieldNotes                     = "notes"
	FieldWithheldCategories        = "withheld_categories"
	FieldWithheldTags              = "withheld_tags"
	FieldCollection                = "collection"
	FieldCollectionOrder           = "collection_order"
	FieldPostWidth                 = "post_width"
	FieldPostHeight                = "post_height"
	FieldPostSize                  = "post_size"
	FieldPostExt                   = "post_ext"
	FieldMD5                       = "md5"
)
