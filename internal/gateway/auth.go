// Package gateway authenticates callers and authorizes Agent invocations.
package gateway

import (
	"context"
	"errors"
	"slices"
	"strings"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedauthentication "k8s.io/client-go/kubernetes/typed/authentication/v1"
	typedauthorization "k8s.io/client-go/kubernetes/typed/authorization/v1"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

// GatewayAudience is the audience requested for projected gateway tokens.
const GatewayAudience = api.GatewayAudience

// ErrUnauthenticated indicates a missing or unacceptable caller credential.
var ErrUnauthenticated = errors.New("invalid gateway credential")

// ReviewClient is the part of a Kubernetes clientset needed by the gateway.
type ReviewClient interface {
	AuthenticationV1() typedauthentication.AuthenticationV1Interface
	AuthorizationV1() typedauthorization.AuthorizationV1Interface
}

// Authorizer delegates every decision to Kubernetes for one configured namespace.
type Authorizer struct {
	Reviews   ReviewClient
	Namespace string
}

// Authenticate reviews a raw bearer token. Review failures are kept separate
// from rejected credentials and never include a token or server response.
func (a *Authorizer) Authenticate(ctx context.Context, token string) (authenticationv1.UserInfo, error) {
	var empty authenticationv1.UserInfo
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return empty, ErrUnauthenticated
	}
	if a.Reviews == nil || len(validation.ValidateNamespaceName(a.Namespace, false)) != 0 {
		return empty, errors.New("invalid gateway review configuration")
	}
	review, err := a.Reviews.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{
		Spec: authenticationv1.TokenReviewSpec{Token: token, Audiences: []string{GatewayAudience}},
	}, metav1.CreateOptions{})
	// Rejected tokens can include a diagnostic. Only a contradictory
	// successful review with an error is an indeterminate decision.
	if err != nil || review == nil || (review.Status.Authenticated && review.Status.Error != "") {
		return empty, errors.New("token review failed")
	}
	status := review.Status
	if !status.Authenticated || !slices.Contains(status.Audiences, GatewayAudience) || !a.accepts(status.User) {
		return empty, ErrUnauthenticated
	}
	return status.User, nil
}

func (a *Authorizer) accepts(user authenticationv1.UserInfo) bool {
	name, ok := strings.CutPrefix(user.Username, "system:serviceaccount:"+a.Namespace+":")
	return ok && name != "default" && len(validation.ValidateServiceAccountName(name, false)) == 0 &&
		strings.TrimSpace(user.UID) != "" &&
		slices.Contains(user.Groups, "system:serviceaccounts") &&
		slices.Contains(user.Groups, "system:serviceaccounts:"+a.Namespace)
}

// CanInvoke checks the authenticated caller against the named Agent. Check
// again at invocation time so a previous discovery grant cannot outlive RBAC.
func (a *Authorizer) CanInvoke(ctx context.Context, user authenticationv1.UserInfo, name string) (bool, error) {
	if a.Reviews == nil || len(validation.ValidateNamespaceName(a.Namespace, false)) != 0 {
		return false, errors.New("invalid gateway review configuration")
	}
	if !a.accepts(user) || len(validation.NameIsDNS1035Label(name, false)) != 0 {
		return false, nil
	}
	spec := authorizationv1.SubjectAccessReviewSpec{
		User: user.Username, UID: user.UID, Groups: user.Groups,
		ResourceAttributes: &authorizationv1.ResourceAttributes{
			Namespace: a.Namespace, Verb: "invoke", Group: "agents.kohort.dev",
			Version: "v1alpha1", Resource: "agents", Name: name,
		},
	}
	if user.Extra != nil {
		spec.Extra = make(map[string]authorizationv1.ExtraValue, len(user.Extra))
		for key, values := range user.Extra {
			spec.Extra[key] = authorizationv1.ExtraValue(values)
		}
	}
	review, err := a.Reviews.AuthorizationV1().SubjectAccessReviews().Create(ctx,
		&authorizationv1.SubjectAccessReview{Spec: spec}, metav1.CreateOptions{})
	if err != nil || review == nil || review.Status.EvaluationError != "" {
		return false, errors.New("subject access review failed")
	}
	if review.Status.Allowed && review.Status.Denied {
		return false, errors.New("contradictory Kubernetes access decision")
	}
	return review.Status.Allowed, nil
}
