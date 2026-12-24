package drive

import (
	"context"
	"net/http"
	"net/url"
)

// Change says that something about a file is different: its name, content, place
// or existence.
type Change struct {
	FileID  string
	Parents []string // the folders it is in now
	Gone    bool     // trashed, deleted or no longer shared
}

// ChangeToken marks the present moment for a later call to Changes.
func (c *Client) ChangeToken(ctx context.Context) (string, error) {
	var r struct{ StartPageToken string }
	err := c.do(ctx, http.MethodGet, "/changes/startPageToken", url.Values{"supportsAllDrives": {"true"}}, nil, &r)
	return r.StartPageToken, err
}

// Changes returns up to 1000 changes made since token was issued, and the token
// to continue from. more is true when there are others right now.
func (c *Client) Changes(ctx context.Context, token string) (changes []Change, next string, more bool, err error) {
	var r struct {
		NextPageToken, NewStartPageToken string
		Changes                          []struct {
			FileID  string
			Removed bool
			File    struct {
				Parents []string
				Trashed bool
			}
		}
	}
	err = c.do(ctx, http.MethodGet, "/changes", url.Values{
		"pageToken":                 {token},
		"pageSize":                  {"1000"},
		"supportsAllDrives":         {"true"},
		"includeItemsFromAllDrives": {"true"},
		"fields":                    {"nextPageToken,newStartPageToken,changes(fileId,removed,file(parents,trashed))"},
	}, nil, &r)
	if err != nil {
		return nil, "", false, err
	}
	for _, ch := range r.Changes {
		if ch.FileID != "" { // others are about shared drives themselves
			changes = append(changes, Change{ch.FileID, ch.File.Parents, ch.Removed || ch.File.Trashed})
		}
	}
	if r.NextPageToken != "" {
		return changes, r.NextPageToken, true, nil
	}
	return changes, r.NewStartPageToken, false, nil
}
