package metadataassets

import (
	"context"
	"errors"
	"time"
)

// DatasourceTags observes a published datasource without traversing its fields.
func (c *Client) DatasourceTags(ctx context.Context, luid string) (DatasourceDescriptions, error) {
	out := DatasourceDescriptions{LUID: luid, ObservedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := exact(luid); err != nil {
		return out, err
	}
	const query = `query DatasourceTags($parent:String!){parents:publishedDatasourcesConnection(filter:{luid:$parent},first:2,permissionMode:OBFUSCATE_RESULTS){nodes{id luid name ` + graphTagFields + `}}}`
	env, r, err := c.graph(ctx, query, map[string]any{"parent": luid})
	out.TableauRequestID = r.TableauRequestID
	if err != nil {
		return out, err
	}
	parent, err := selectParent(env, luid)
	if err != nil {
		return out, protocol("catalog.metadata.read", r, err)
	}
	if parent.ID == "" || parent.Name == "" {
		return out, protocol("catalog.metadata.read", r, errors.New("datasource identity incomplete"))
	}
	out.Identity = identity(*parent, "datasource")
	out.Tags, out.TagsObserved = graphTagValues(parent.Tags)
	out.Complete = out.TagsObserved
	return out, nil
}
