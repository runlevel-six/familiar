// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/promtext"
)

// tools is the designer's side (D49): save, list and read drafts. Nothing
// here can publish: Open PR is only on the web side, behind the owner.
func tools(st *store, public string, m *promtext.Registry) []mcp.Tool {
	link := func(d *Draft) string { return strings.TrimRight(public, "/") + pageURL(d) }
	return []mcp.Tool{
		{
			Name: "save_draft", Title: "Save a design draft",
			Description: "Save a design document as a new version of a draft, for the owner to review on the drafts page and publish. " +
				"name becomes docs/designs/<name>.md in the repository. Send the whole document each time. " +
				"For a long document, send it in parts in order: final=false for every part but the last, then final=true; the parts are joined exactly as sent. " +
				"Reply to the owner with the link it returns; don't paste the document into the chat.",
			InputSchema: mcp.Object(map[string]any{
				"repository": mcp.Str("owner/name of the repository the design is for"),
				"name":       mcp.Str("Document name: lower case letters, digits and hyphens"),
				"markdown":   mcp.Str("The document, or this part of it"),
				"final":      mcp.Bool("false while more parts follow; true (the default) for the last or only part"),
				"note":       mcp.Str("Optional: what changed in this version, in a few words"),
			}, "repository", "name", "markdown"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				in := struct {
					Repository string `json:"repository"`
					Name       string `json:"name"`
					Markdown   string `json:"markdown"`
					Final      *bool  `json:"final"`
					Note       string `json:"note"`
				}{}
				if err := mcp.Decode(args, &in); err != nil {
					return nil, err
				}
				final := in.Final == nil || *in.Final
				if len(in.Note) > 200 {
					in.Note = in.Note[:200]
				}
				d, added, err := st.Save(in.Repository, in.Name, in.Markdown, in.Note, final)
				if err != nil {
					return nil, mcp.Errorf("%v", err)
				}
				if !final {
					return map[string]any{"held": true, "note": "Part held. Send the next part, and the last with final=true."}, nil
				}
				v := d.Latest()
				if added {
					m.Inc("drafts_saved_total")
				}
				return map[string]any{"saved": added, "unchanged": !added, "version": v.N, "bytes": v.Bytes,
					"path": d.Path(), "url": link(d)}, nil
			},
		},
		{
			Name: "list_drafts", Title: "List drafts",
			Description: "List the saved drafts: repository, name, number of versions, when last saved, the page link, and the PR if the owner opened one.",
			InputSchema: mcp.Object(map[string]any{}),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct{}
				if err := mcp.Decode(args, &in); err != nil {
					return nil, err
				}
				list, err := st.List()
				if err != nil {
					return nil, err
				}
				out := []map[string]any{}
				for _, d := range list {
					out = append(out, map[string]any{"repository": d.Repo, "name": d.Slug, "versions": len(d.Versions),
						"latest": d.Latest().N, "saved_at": d.Latest().SavedAt, "url": link(d), "pr": d.PR})
				}
				return map[string]any{"drafts": out}, nil
			},
		},
		{
			Name: "read_draft", Title: "Read a draft",
			Description: "Read a saved draft's text (the latest version, or a given one), to continue working on it.",
			InputSchema: mcp.Object(map[string]any{
				"repository": mcp.Str("owner/name"),
				"name":       mcp.Str("Document name"),
				"version":    mcp.Int("Version number (default: the latest)", 1, 100000),
			}, "repository", "name"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					Repository string `json:"repository"`
					Name       string `json:"name"`
					Version    int    `json:"version"`
				}
				if err := mcp.Decode(args, &in); err != nil {
					return nil, err
				}
				d, err := st.Get(in.Repository, in.Name)
				if err != nil {
					return nil, mcp.Errorf("no draft %s in %s", in.Name, in.Repository)
				}
				v, content, err := st.Content(d, in.Version)
				if err != nil {
					return nil, mcp.Errorf("no version %d", in.Version)
				}
				return map[string]any{"version": v.N, "saved_at": v.SavedAt, "markdown": string(content), "url": link(d)}, nil
			},
		},
	}
}
