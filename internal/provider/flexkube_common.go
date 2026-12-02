package provider

import (
	"errors"
	"regexp"

	"terraform-provider-i3dnet/internal/flexkube_api"

	"github.com/hashicorp/terraform-plugin-framework/diag"
)

var (
	hhmm     = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)
	dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	// contractID is the API's contractId format (fm-inventory's).
	contractID = regexp.MustCompile(`^[A-Z0-9_\-.]{1,240}$`)
)

// flexkubeClientFromProviderData extracts the FlexKube API client the same way
// clientFromProviderData extracts the One API client.
func flexkubeClientFromProviderData(providerData any, diags *diag.Diagnostics) *flexkube_api.ClientWithResponses {
	data := clientsFromProviderData(providerData, diags)
	if data == nil {
		return nil
	}

	return data.flexkube
}

// addFlexkubeErrorToDiags reports a FlexKube API failure: summary = problem
// title, detail = message, problem detail, field errors, offered versions,
// code and request id. Any other error is reported under message.
func addFlexkubeErrorToDiags(message string, err error, diags *diag.Diagnostics) {
	var apiErr *flexkube_api.APIError
	if errors.As(err, &apiErr) {
		diags.AddError(apiErr.Summary(), message+"\n"+apiErr.DiagnosticDetail())
		return
	}

	diags.AddError(message, err.Error())
}
