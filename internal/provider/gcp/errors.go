package gcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/AC40/salvo/internal/provider"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
)

// userError is an error whose text is written for the user. errors.Is finds
// the kind (provider.ErrNotFound and friends), and the text shows no chain of
// wrapped Go errors.
type userError struct {
	msg  string
	kind error
}

func (e *userError) Error() string { return e.msg }
func (e *userError) Unwrap() error { return e.kind }

func isNotFound(err error) bool {
	var ge *googleapi.Error
	return errors.As(err, &ge) && ge.Code == http.StatusNotFound
}

func isConflict(err error) bool {
	var ge *googleapi.Error
	return errors.As(err, &ge) && ge.Code == http.StatusConflict
}

func isBadRequest(err error) bool {
	var ge *googleapi.Error
	return errors.As(err, &ge) && ge.Code == http.StatusBadRequest
}

// isTransient is true for a failure that a second try can cure.
func isTransient(err error) bool {
	var ge *googleapi.Error
	if errors.As(err, &ge) {
		return ge.Code >= 500 || ge.Code == http.StatusTooManyRequests
	}
	var ue *userError
	if errors.As(err, &ue) {
		return false
	}
	// Not an answer of the API: a broken connection or a timeout.
	return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// fail turns an error of an API call into an error for the user. what is the
// thing that did not work, as a verb phrase: "create the server salvo-dev".
func (p *Provider) fail(err error, what string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var ue *userError
	if errors.As(err, &ue) {
		return err
	}
	var ge *googleapi.Error
	if errors.As(err, &ge) {
		reasons := make([]string, 0, len(ge.Errors))
		msg := ge.Message
		for _, it := range ge.Errors {
			reasons = append(reasons, it.Reason)
			if msg == "" {
				msg = it.Message
			}
		}
		if msg == "" {
			msg = http.StatusText(ge.Code)
		}
		return p.classify(ge.Code, reasons, msg, what)
	}
	text := err.Error()
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "could not find default credentials"):
		return &userError{
			msg:  "There is no Google Cloud login on this computer. Paste a service account key, or run: gcloud auth application-default login",
			kind: provider.ErrUnauthorized,
		}
	case strings.Contains(low, "invalid_grant"), strings.Contains(low, "invalid_rapt"),
		strings.Contains(low, "invalid_client"), strings.Contains(low, "unauthorized_client"),
		strings.Contains(low, "account not found"), strings.Contains(low, "reauth"):
		fix := "Make a new key for the service account and connect the provider again."
		if p.key == nil {
			fix = "Run: gcloud auth application-default login"
		}
		return &userError{
			msg:  "Google Cloud did not accept the login. The key is deleted or the login is too old. " + fix,
			kind: provider.ErrUnauthorized,
		}
	}
	return &userError{msg: fmt.Sprintf("Google Cloud could not %s: %s", what, text)}
}

var (
	permissionRE = regexp.MustCompile(`'([a-zA-Z]+\.[a-zA-Z.]+)' permission`)
	quotaRE      = regexp.MustCompile(`(?i)quota\b.*\bexceeded|exceeded\b.*\bquota`)
)

// isCapacity is true when the cloud has no stock of a type in a zone, or when
// the project may not have more of it. In both cases another type or zone
// can work, so the engine gets provider.ErrNoCapacity.
func isCapacity(codes []string, msg string) bool {
	for _, c := range codes {
		u := strings.ToUpper(c)
		if strings.Contains(u, "RESOURCE_POOL_EXHAUSTED") || u == "QUOTA_EXCEEDED" || u == "QUOTAEXCEEDED" ||
			u == "STOCKOUT" || u == "REGIONAL_RESOURCE_POOL_EXHAUSTED" || u == "RESOURCE_AVAILABILITY" {
			return true
		}
	}
	low := strings.ToLower(msg)
	return strings.Contains(low, "does not have enough resources") ||
		strings.Contains(low, "resource_pool_exhausted") ||
		strings.Contains(low, "currently unavailable in the") ||
		quotaRE.MatchString(msg)
}

func isRateLimit(status int, codes []string) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	for _, c := range codes {
		switch strings.ToLower(c) {
		case "ratelimitexceeded", "userratelimitexceeded", "rate_limit_exceeded":
			return true
		}
	}
	return false
}

// classify builds the error for one failure. status is the HTTP status, codes
// are the reasons of an HTTP error or the codes of a failed operation, and
// msg is the text of Google.
func (p *Provider) classify(status int, codes []string, msg, what string) error {
	low := strings.ToLower(msg)
	has := func(code string) bool {
		for _, c := range codes {
			if strings.EqualFold(c, code) {
				return true
			}
		}
		return false
	}
	switch {
	case isRateLimit(status, codes):
		return &userError{msg: fmt.Sprintf("Google Cloud could not %s, because the project sends too many requests. Wait a minute and try again. (%s)", what, msg)}

	case isCapacity(codes, msg):
		return &userError{msg: fmt.Sprintf("Google Cloud could not %s: %s", what, msg), kind: provider.ErrNoCapacity}

	case status == http.StatusUnauthorized:
		fix := "Make a new key for the service account and connect the provider again."
		if p.key == nil {
			fix = "Run: gcloud auth application-default login"
		}
		return &userError{msg: "Google Cloud did not accept the login for the project " + p.project + ". " + fix, kind: provider.ErrUnauthorized}

	case has("accessNotConfigured"), has("SERVICE_DISABLED"),
		strings.Contains(low, "has not been used in project"), strings.Contains(low, "it is disabled"):
		api, id := "Compute Engine API", "compute.googleapis.com"
		if strings.Contains(low, "billing api") || strings.Contains(low, "cloudbilling") {
			api, id = "Cloud Billing API", "cloudbilling.googleapis.com"
		}
		return &userError{
			msg: fmt.Sprintf("The %s is off in the project %s. Turn it on here, wait a minute, and try again: https://console.cloud.google.com/apis/library/%s?project=%s",
				api, p.project, id, p.project),
			kind: provider.ErrUnauthorized,
		}

	case has("billingNotEnabled"), has("BILLING_DISABLED"),
		strings.Contains(low, "billing") && (strings.Contains(low, "enable") || strings.Contains(low, "disabled")):
		return &userError{
			msg: fmt.Sprintf("The project %s has no billing account, so it cannot make servers. Connect one here: https://console.cloud.google.com/billing/linkedaccount?project=%s",
				p.project, p.project),
			kind: provider.ErrUnauthorized,
		}

	case strings.Contains(low, "serviceaccounts.actas"), strings.Contains(low, "serviceaccountuser"),
		strings.Contains(low, "access to service account"):
		return &userError{
			msg: fmt.Sprintf("The account may not %s, because it may not use the default service account of the servers. Give it the role Service Account User (roles/iam.serviceAccountUser) in the project %s. (%s)",
				what, p.project, msg),
			kind: provider.ErrUnauthorized,
		}

	case status == http.StatusForbidden, has("PERMISSION_DENIED"), has("forbidden"):
		if m := permissionRE.FindStringSubmatch(msg); m != nil {
			return &userError{
				msg: fmt.Sprintf("The account may not %s. It lacks the permission %s. Give it the role %s in the project %s.",
					what, m[1], roleFor(m[1]), p.project),
				kind: provider.ErrUnauthorized,
			}
		}
		return &userError{
			msg: fmt.Sprintf("Google Cloud did not allow the account to %s: %s Check that the account has the roles Compute Admin (roles/compute.admin) and Service Account User (roles/iam.serviceAccountUser) in the project %s.",
				what, sentence(msg), p.project),
			kind: provider.ErrUnauthorized,
		}

	case status == http.StatusNotFound:
		return &userError{msg: fmt.Sprintf("Google Cloud could not %s: %s", what, msg), kind: provider.ErrNotFound}
	}
	return &userError{msg: fmt.Sprintf("Google Cloud could not %s: %s", what, msg)}
}

// roleFor names the role that holds a permission.
func roleFor(permission string) string {
	switch {
	case strings.HasPrefix(permission, "iam.serviceAccounts."):
		return "Service Account User (roles/iam.serviceAccountUser)"
	case strings.HasPrefix(permission, "compute."):
		return "Compute Admin (roles/compute.admin)"
	}
	return "Compute Admin (roles/compute.admin) or a role that holds this permission"
}

// sentence ends a text with a full stop.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasSuffix(s, ".") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "?") {
		return s
	}
	return s + "."
}

// opError returns the error of a finished operation, or nil when it worked.
func (p *Provider) opError(op *compute.Operation, what string) error {
	if op == nil {
		return nil
	}
	if op.Error == nil || len(op.Error.Errors) == 0 {
		if op.HttpErrorStatusCode >= 400 {
			msg := op.HttpErrorMessage
			if msg == "" {
				msg = http.StatusText(int(op.HttpErrorStatusCode))
			}
			return p.classify(int(op.HttpErrorStatusCode), nil, msg, what)
		}
		return nil
	}
	codes := make([]string, 0, len(op.Error.Errors))
	msgs := make([]string, 0, len(op.Error.Errors))
	for _, e := range op.Error.Errors {
		codes = append(codes, e.Code)
		if e.Message != "" {
			msgs = append(msgs, e.Message)
		}
	}
	msg := strings.Join(msgs, " ")
	if msg == "" {
		msg = strings.Join(codes, ", ")
	}
	return p.classify(int(op.HttpErrorStatusCode), codes, msg, what)
}

// waitOp waits until an operation is done. wait is the call that asks the
// API to hold the request until the operation ends or about two minutes are
// over, so the loop asks again until the status is DONE.
func (p *Provider) waitOp(ctx context.Context, op *compute.Operation, what string, wait func(name string) (*compute.Operation, error)) error {
	failures := 0
	for {
		if op.Status == "DONE" {
			return p.opError(op, what)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		next, err := wait(op.Name)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failures++
			if !isTransient(err) || failures > 5 {
				return p.fail(err, what)
			}
			if err := sleep(ctx, p.poll); err != nil {
				return err
			}
			continue
		}
		failures = 0
		op = next
		if op.Status != "DONE" {
			// The API may answer before the operation is done. Do not ask
			// again at once.
			if err := sleep(ctx, p.poll); err != nil {
				return err
			}
		}
	}
}

func (p *Provider) waitZone(ctx context.Context, svc *compute.Service, zone string, op *compute.Operation, what string) error {
	return p.waitOp(ctx, op, what, func(name string) (*compute.Operation, error) {
		return svc.ZoneOperations.Wait(p.project, zone, name).Context(ctx).Do()
	})
}

func (p *Provider) waitGlobal(ctx context.Context, svc *compute.Service, op *compute.Operation, what string) error {
	return p.waitOp(ctx, op, what, func(name string) (*compute.Operation, error) {
		return svc.GlobalOperations.Wait(p.project, name).Context(ctx).Do()
	})
}
