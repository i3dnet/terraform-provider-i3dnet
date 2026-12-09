package flexkube_api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const maxRawBodyBytes = 1024

// APIError is a non-2xx FlexKube API response. A problem document
// (application/problem+json) fills Problem; any other body is kept in RawBody,
// truncated to 1 KiB.
type APIError struct {
	StatusCode int
	Problem    *Problem
	RawBody    string
}

// Code is the problem code, or "" when the body was not a problem document.
func (e *APIError) Code() string {
	if e.Problem == nil {
		return ""
	}
	return e.Problem.Code
}

// CheckResponse returns nil for a 2xx status and an *APIError otherwise.
func CheckResponse(statusCode int, body []byte) error {
	if statusCode >= 200 && statusCode < 300 {
		return nil
	}

	apiErr := &APIError{StatusCode: statusCode}

	var problem Problem
	if err := json.Unmarshal(body, &problem); err == nil && (problem.Title != "" || problem.Code != "") {
		apiErr.Problem = &problem
		return apiErr
	}

	if len(body) > maxRawBodyBytes {
		body = body[:maxRawBodyBytes]
	}
	apiErr.RawBody = strings.ToValidUTF8(string(body), "")

	return apiErr
}

// Response is a decoded 2xx response with the headers the caller needs
// (ETag, Location).
type Response[T any] struct {
	Body   T
	Header http.Header
	Status int
}

// Do completes a call to a generated raw method, e.g.
// Do[Cluster](c.GetCluster(ctx, id)). It reads the body, returns the
// CheckResponse error for a non-2xx status and only then decodes the 2xx JSON
// body into T. A 2xx body that does not decode is reported as ErrNoResponse.
func Do[T any](resp *http.Response, err error) (Response[T], error) {
	var out Response[T]
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		if !errors.Is(err, ErrNoResponse) {
			err = fmt.Errorf("%w: %w", ErrNoResponse, err)
		}
		return out, err
	}

	if err := CheckResponse(resp.StatusCode, body); err != nil {
		return out, err
	}

	out.Header = resp.Header
	out.Status = resp.StatusCode

	if _, raw := any(&out.Body).(*[]byte); raw {
		out.Body = any(body).(T)
		return out, nil
	}

	if err := json.Unmarshal(body, &out.Body); err != nil {
		return out, fmt.Errorf("could not decode HTTP %d response body: %w: %w", resp.StatusCode, ErrNoResponse, err)
	}

	return out, nil
}

func (e *APIError) Error() string {
	return e.Summary() + ": " + e.DiagnosticDetail()
}

// Summary is the diagnostic summary: the problem title, or the HTTP status
// when the body was not a problem document.
func (e *APIError) Summary() string {
	if e.Problem != nil && e.Problem.Title != "" {
		return e.Problem.Title
	}

	return fmt.Sprintf("FlexKube API returned HTTP %d %s", e.StatusCode, http.StatusText(e.StatusCode))
}

// DiagnosticDetail carries everything in the problem document a customer
// needs to act or to open a support ticket.
func (e *APIError) DiagnosticDetail() string {
	var b strings.Builder

	switch e.StatusCode {
	case http.StatusUnauthorized:
		b.WriteString("The API gateway rejected the credentials: check the provider api_key.\n")
	case http.StatusForbidden:
		if e.Code() == "E040090" {
			b.WriteString("This account is not enabled for FlexKube yet: ask i3D.net support to enable it.\n")
		}
	case http.StatusConflict:
		if e.Code() == "E040530" {
			b.WriteString("The paying account has no network (VLAN): create one, or ask i3D.net support, then apply again.\n")
		}
	}

	p := e.Problem
	if p == nil {
		fmt.Fprintf(&b, "Status code: %d\nBody: %s", e.StatusCode, e.RawBody)
		return b.String()
	}

	if p.Detail != nil && *p.Detail != "" {
		b.WriteString(*p.Detail + "\n")
	}
	if p.Errors != nil {
		for _, fe := range *p.Errors {
			field, msg := "", ""
			if fe.Field != nil {
				field = *fe.Field
			}
			if fe.Message != nil {
				msg = *fe.Message
			}
			if field != "" {
				fmt.Fprintf(&b, "- %s: %s\n", field, msg)
			} else {
				fmt.Fprintf(&b, "- %s\n", msg)
			}
		}
	}
	if p.OfferedVersions != nil {
		fmt.Fprintf(&b, "Versions offered for this cluster: %s\n", joinOrNone(*p.OfferedVersions))
	}
	if p.ProvisionableVersions != nil {
		fmt.Fprintf(&b, "Versions i3D.net can image: %s\n", joinOrNone(*p.ProvisionableVersions))
	}
	fmt.Fprintf(&b, "Code: %s (retryable: %t)\n", p.Code, p.Retryable)
	if p.RequestId != nil && *p.RequestId != "" {
		fmt.Fprintf(&b, "Request ID: %s (quote this to i3D.net support)\n", *p.RequestId)
	}
	if p.TraceId != "" {
		fmt.Fprintf(&b, "Trace ID: %s\n", p.TraceId)
	}

	return strings.TrimRight(b.String(), "\n")
}

func joinOrNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

// IsStatus reports whether err is an *APIError with the given HTTP status.
func IsStatus(err error, status int) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == status
}
