package pulse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/ahillspace/tadx/internal/tableau"
	"github.com/ahillspace/tadx/internal/value"
)

// PatchDefinition checks the update acknowledgement. The action independently
// reads the definition to verify what was saved.
func (c *Client) PatchDefinition(ctx context.Context, patch value.PulseDefinitionPatch) (string, error) {
	if patch.DefinitionID == "" || (patch.Name == nil && patch.Description == nil && patch.Specification == nil) {
		return "", errors.New("an exact definition ID and a changed field are required")
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return "", err
	}
	response, err := c.do(ctx, tableau.Request{
		Method: http.MethodPatch, Path: pulsePath + "/definitions/" + url.PathEscape(patch.DefinitionID), Body: body,
		ContentType: "application/vnd.tableau.metricqueryservice.v1.UpdateDefinitionRequest+json",
		Accept:      "application/vnd.tableau.metricqueryservice.v1.UpdateDefinitionResponse+json", Operation: "pulse.definition.update", MaxResponseBytes: maxResponseBytes, StructuredFailures: true,
	})
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		return "", protocol("pulse.definition.update", response, fmt.Errorf("Pulse update returned HTTP %d, expected 200", response.StatusCode), false)
	}
	var ack struct {
		Definition struct {
			Metadata struct {
				ID string `json:"id"`
			} `json:"metadata"`
		} `json:"definition"`
	}
	if err := json.Unmarshal(response.Body, &ack); err != nil || ack.Definition.Metadata.ID != patch.DefinitionID {
		return "", protocol("pulse.definition.update", response, errors.New("Pulse update response did not acknowledge the requested definition ID"), false)
	}
	return response.TableauRequestID, nil
}
