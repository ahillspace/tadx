package pulse

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/ahillspace/tadx/internal/value"
)

// ReconcileMetric reads saved state by authoritative identity. List visibility is
// neither necessary nor sufficient evidence that a requested variant was saved.
func (c *Client) ReconcileMetric(ctx context.Context, expected ExpectedMetric) (Reconciliation, error) {
	if expected.MetricLUID == "" || expected.DefinitionLUID == "" || expected.DatasourceLUID == "" || expected.Specification == nil {
		return Reconciliation{}, errors.New("Pulse metric reconciliation requires metric, definition, datasource LUIDs and the requested specification")
	}
	result := Reconciliation{Status: "pending_readback"}
	if expected.SiteLUID != "" && expected.SiteLUID != c.session.SiteLUID() {
		result.Status = "ownership_mismatch"
		return result, nil
	}
	pollCtx, cancel := context.WithTimeout(ctx, c.pollTimeout)
	defer cancel()
	for {
		if err := pollCtx.Err(); err != nil {
			return result, err
		}
		result.Attempts++
		if result.Metric.LUID == "" {
			metric, err := c.GetMetric(pollCtx, expected.MetricLUID)
			if err != nil {
				if pollCtx.Err() != nil {
					return result, pollCtx.Err()
				}
				if statusCode(err) != 404 {
					return result, err
				}
			} else {
				result.TableauRequestID = metric.TableauRequestID
				if metric.LUID != expected.MetricLUID || metric.DefinitionLUID != expected.DefinitionLUID || (metric.SiteLUID != "" && metric.SiteLUID != c.session.SiteLUID()) {
					result.Status = "ownership_mismatch"
					return result, nil
				}
				if !value.PulseMetricDatasourceMatches(metric.Specification, expected.DatasourceLUID) {
					result.Status = "ownership_mismatch"
					return result, nil
				}
				if !sameMetricSpecification(metric.Specification, expected.Specification) {
					result.Status = "specification_mismatch"
					return result, nil
				}
				result.Metric = metric
				result.SpecificationVerified = true
			}
		}
		if result.Metric.LUID != "" {
			definition, err := c.GetDefinition(pollCtx, expected.DefinitionLUID)
			if err != nil {
				if pollCtx.Err() != nil {
					return result, pollCtx.Err()
				}
				if statusCode(err) != 404 {
					return result, err
				}
			} else {
				result.TableauRequestID = definition.TableauRequestID
				if definition.LUID != expected.DefinitionLUID || definition.DatasourceLUID != expected.DatasourceLUID {
					result.Status = "ownership_mismatch"
					return result, nil
				}
				result.Definition = definition
				result.OwnershipVerified = true
				result.Status = "verified"
				return result, nil
			}
		}
		timer := time.NewTimer(c.pollInterval)
		select {
		case <-pollCtx.Done():
			timer.Stop()
			return result, pollCtx.Err()
		case <-timer.C:
		}
	}
}

// Compare saved configuration losslessly, allowing only unordered dimensional
// filters/values and the datasource reference that the server adds to metrics.
func sameMetricSpecification(saved, requested map[string]any) bool {
	if saved == nil || requested == nil {
		return false
	}
	saved = maps.Clone(saved)
	requested = maps.Clone(requested)
	delete(saved, "datasource")
	delete(requested, "datasource")
	if len(saved) != len(requested) {
		return false
	}
	for key, want := range requested {
		got, ok := saved[key]
		if !ok {
			return false
		}
		if same, err := value.SamePulseMetricSetting(key, got, want); err != nil || !same {
			return false
		}
	}
	return true
}

func statusCode(err error) int {
	var status interface{ HTTPStatus() int }
	if errors.As(err, &status) {
		return status.HTTPStatus()
	}
	return 0
}
