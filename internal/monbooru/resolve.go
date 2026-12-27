package monbooru

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"github.com/monbooru/monloader/internal/outcome"
	"github.com/monbooru/monwire/loader"
	"github.com/monbooru/monwire/send"
)

// ResolveTags asks the gallery about names without creating anything.
func (c *Client) ResolveTags(ctx context.Context, gallery string, names []string) ([]loader.ResolvedTag, error) {
	buf, _ := json.Marshal(loader.ResolveRequest{Names: names})
	resp, body, err := c.do(ctx, http.MethodPost, withGallery(c.base()+"/api/v1/tags/resolve", gallery), "application/json", bytes.NewReader(buf), c.token())
	if err != nil {
		return nil, transportError(ctx, err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return nil, &outcome.CodedError{Code: send.CodeMonbooruRejected, Msg: "monbooru v1.24.0 or newer fills the gallery column"}
	default:
		return nil, &outcome.CodedError{Code: send.CodeMonbooruRejected, Msg: apiErrMessage(body, resp.Status)}
	}
	var out loader.ResolveResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, notJSON(resp.Status)
	}
	return out.Results, nil
}
