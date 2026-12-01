# Updating a Pulse definition

`tadx pulse definition update --environment <alias> --id <definition-id>` accepts `--name`, `--description` and `--measure-field`.
At least one change is required.
An explicitly empty description clears the saved text.
A measure edit resolves the new field against the existing datasource and checks compatibility with the saved aggregation.
Other forms of measure specification require a separate authoring contract.

Preview reads the existing definition and renders its field-level diff.
Execution rereads the target before sending a change and checks the exact site’s saved mutation consent at dispatch.
A request that already matches the saved definition returns unchanged.
Tableau documents no conditional version parameter for PATCH, so another writer can still act between the final read and submission.

TADX rejects an exact selector, requested value or returned definition setting that contains the authenticated PAT or a session token.
An update rejects a definition with repeated JSON keys because its saved settings are ambiguous.
The credential check covers nested configuration keys and values, and rechecks admitted data when authentication renews.
A protected value cannot become a diff, a new field value or a saved recovery hint.

The wire operation is `PATCH /api/-/pulse/definitions/{definition_id}`.
It carries the same definition ID in the body, the authenticated site header, and the versioned UpdateDefinitionRequest and UpdateDefinitionResponse JSON media types.
The request includes only changed top-level settings.
A measure change sends the complete observed specification with the one nested field replaced, preserving filters, aggregation, time configuration and additional settings.
The client requires HTTP 200 and the matching definition identity in the response.
An independent GET then compares saved business configuration, including settings outside the submitted patch.
A failed check reports the acknowledged write and the original definition ID for inspection.
Tableau Cloud has supported this operation since REST 3.21 and requires write and publish access to the underlying datasource.
See [Update metric definition in the Pulse REST reference](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_pulse.htm#MetricQueryService_UpdateDefinition) and [Tableau’s request and response schemas](https://help.tableau.com/current/api/rest_api/en-us/REST/TAG/index.html#operation/MetricQueryService_UpdateDefinition).

The update targets the original definition ID.
Updating the definition changes what its dependent metrics measure.
Tableau defines separate effects for filter edits and cascades definition deletion to child metrics.
See [Tableau's guidance on editing and deleting metric definitions](https://help.tableau.com/current/online/en-us/pulse_create_metrics.htm).

A local TLS fixture exercises the CLI from preview through saved readback.
A measure change in the fixture retains both pre-existing metric IDs and the saved business settings outside the edited field.
Live Tableau Cloud behavior, including effects on existing metric identities and subscribers, still requires qualification on an authorized site.
