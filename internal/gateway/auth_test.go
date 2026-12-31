package gateway

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

const (
	reviewNamespace = "research"
	reviewToken     = "opaque-test-credential"
	reviewAgent     = "reviewer"
)

func acceptedToken() authenticationv1.TokenReviewStatus {
	return authenticationv1.TokenReviewStatus{
		Authenticated: true,
		Audiences:     []string{"kohort-gateway"},
		User: authenticationv1.UserInfo{
			Username: "system:serviceaccount:research:caller.bot",
			UID:      "caller-uid",
			Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:research", "system:authenticated"},
			Extra:    map[string]authenticationv1.ExtraValue{"authentication.kubernetes.io/pod-name": {"caller-pod"}},
		},
	}
}

func TestAuthenticate(t *testing.T) {
	client := fake.NewClientset()
	a := Authorizer{Reviews: client, Namespace: reviewNamespace}
	status := acceptedToken()
	client.PrependReactor("create", "tokenreviews", func(action clienttesting.Action) (bool, runtime.Object, error) {
		request := action.(clienttesting.CreateAction).GetObject().(*authenticationv1.TokenReview)
		if action.GetNamespace() != "" || request.Spec.Token != reviewToken ||
			!reflect.DeepEqual(request.Spec.Audiences, []string{"kohort-gateway"}) {
			t.Fatal("expected a cluster-scoped token review for the gateway audience")
		}
		return true, &authenticationv1.TokenReview{Status: status}, nil
	})
	got, err := a.Authenticate(t.Context(), reviewToken)
	if err != nil || !reflect.DeepEqual(got, status.User) {
		t.Fatalf("expected all reviewed caller fields, got %+v, %v", got, err)
	}
	for name, mutate := range map[string]func(*authenticationv1.TokenReviewStatus){
		"rejected with diagnostic": func(s *authenticationv1.TokenReviewStatus) {
			s.Authenticated = false
			s.Error = "invalid audience"
		},
		"rejected":           func(s *authenticationv1.TokenReviewStatus) { s.Authenticated = false },
		"no audience":        func(s *authenticationv1.TokenReviewStatus) { s.Audiences = nil },
		"different audience": func(s *authenticationv1.TokenReviewStatus) { s.Audiences = []string{"api-server"} },
		"no UID":             func(s *authenticationv1.TokenReviewStatus) { s.User.UID = "" },
		"no username":        func(s *authenticationv1.TokenReviewStatus) { s.User.Username = "" },
		"human":              func(s *authenticationv1.TokenReviewStatus) { s.User.Username = "someone" },
		"malformed name":     func(s *authenticationv1.TokenReviewStatus) { s.User.Username += ":extra" },
		"default account": func(s *authenticationv1.TokenReviewStatus) {
			s.User.Username = "system:serviceaccount:research:default"
		},
		"different namespace":   func(s *authenticationv1.TokenReviewStatus) { s.User.Username = "system:serviceaccount:other:caller" },
		"no groups":             func(s *authenticationv1.TokenReviewStatus) { s.User.Groups = nil },
		"wrong namespace group": func(s *authenticationv1.TokenReviewStatus) { s.User.Groups[1] = "system:serviceaccounts:other" },
	} {
		t.Run(name, func(t *testing.T) {
			status = acceptedToken()
			mutate(&status)
			got, err := a.Authenticate(t.Context(), reviewToken)
			if !errors.Is(err, ErrUnauthenticated) || !reflect.DeepEqual(got, authenticationv1.UserInfo{}) {
				t.Fatalf("expected rejection and empty user, got %+v, %v", got, err)
			}
		})
	}
}

func TestReviewErrorsDoNotLeakCredentials(t *testing.T) {
	for _, remoteError := range []bool{true, false} {
		client := fake.NewClientset()
		a := Authorizer{Reviews: client, Namespace: reviewNamespace}
		client.PrependReactor("create", "tokenreviews", func(clienttesting.Action) (bool, runtime.Object, error) {
			if remoteError {
				return true, nil, errors.New(reviewToken)
			}
			status := acceptedToken()
			status.Error = reviewToken
			return true, &authenticationv1.TokenReview{Status: status}, nil
		})
		got, err := a.Authenticate(t.Context(), reviewToken)
		if err == nil || errors.Is(err, ErrUnauthenticated) || strings.Contains(err.Error(), reviewToken) ||
			!reflect.DeepEqual(got, authenticationv1.UserInfo{}) {
			t.Fatal("a review failure must return a generic error without a user or credentials")
		}
	}
}

func TestInvalidReviewInputs(t *testing.T) {
	client := fake.NewClientset()
	a := Authorizer{Reviews: client, Namespace: reviewNamespace}
	for _, token := range []string{"", " ", "Bearer token"} {
		if _, err := a.Authenticate(t.Context(), token); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("expected rejection for invalid raw token, got %v", err)
		}
	}
	user := acceptedToken().User
	for _, name := range []string{"", "*", "other/reviewer", "reviewer.invalid"} {
		if ok, _ := a.CanInvoke(t.Context(), user, name); ok {
			t.Errorf("unexpected authorization for %q", name)
		}
	}
	foreign := user
	foreign.Username = "system:serviceaccount:other:caller"
	if ok, _ := a.CanInvoke(t.Context(), foreign, reviewAgent); ok {
		t.Error("cross-namespace caller was accepted")
	}
	a.Namespace = ""
	if _, err := a.Authenticate(t.Context(), reviewToken); err == nil {
		t.Error("missing namespace accepted for authentication")
	}
	if ok, err := a.CanInvoke(t.Context(), user, reviewAgent); ok || err == nil {
		t.Error("missing namespace accepted for authorization")
	}
	if len(client.Actions()) != 0 {
		t.Fatal("invalid inputs reached the API server")
	}
}

func TestCanInvokeReviewsEveryRequest(t *testing.T) {
	client := fake.NewClientset()
	a := Authorizer{Reviews: client, Namespace: reviewNamespace}
	user := acceptedToken().User
	want := authorizationv1.SubjectAccessReviewSpec{
		User: user.Username, UID: user.UID, Groups: user.Groups,
		Extra: map[string]authorizationv1.ExtraValue{"authentication.kubernetes.io/pod-name": {"caller-pod"}},
		ResourceAttributes: &authorizationv1.ResourceAttributes{
			Namespace: reviewNamespace, Verb: "invoke", Group: "agents.kohort.dev", Version: "v1alpha1", Resource: "agents", Name: reviewAgent,
		},
	}
	status := authorizationv1.SubjectAccessReviewStatus{Allowed: true}
	client.PrependReactor("create", "subjectaccessreviews", func(action clienttesting.Action) (bool, runtime.Object, error) {
		request := action.(clienttesting.CreateAction).GetObject().(*authorizationv1.SubjectAccessReview)
		if action.GetNamespace() != "" || !reflect.DeepEqual(request.Spec, want) {
			t.Fatalf("unexpected access review %+v", request.Spec)
		}
		return true, &authorizationv1.SubjectAccessReview{Status: status}, nil
	})
	if ok, err := a.CanInvoke(t.Context(), user, reviewAgent); !ok || err != nil {
		t.Fatalf("grant not honored: %v", err)
	}
	status = authorizationv1.SubjectAccessReviewStatus{Denied: true}
	if ok, err := a.CanInvoke(t.Context(), user, reviewAgent); ok || err != nil {
		t.Fatalf("revoked grant should deny the next invocation, got %v, %v", ok, err)
	}
	status = authorizationv1.SubjectAccessReviewStatus{}
	if ok, err := a.CanInvoke(t.Context(), user, reviewAgent); ok || err != nil {
		t.Fatalf("no opinion should deny invocation, got %v, %v", ok, err)
	}
}

func TestCanInvokeRejectsUncertainDecisions(t *testing.T) {
	for _, tc := range []struct {
		status authorizationv1.SubjectAccessReviewStatus
		err    error
	}{
		{status: authorizationv1.SubjectAccessReviewStatus{Allowed: true, Denied: true}},
		{status: authorizationv1.SubjectAccessReviewStatus{Allowed: true, EvaluationError: "incomplete"}},
		{err: errors.New("unavailable")},
	} {
		client := fake.NewClientset()
		a := Authorizer{Reviews: client, Namespace: reviewNamespace}
		client.PrependReactor("create", "subjectaccessreviews", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, &authorizationv1.SubjectAccessReview{Status: tc.status}, tc.err
		})
		if ok, err := a.CanInvoke(t.Context(), acceptedToken().User, reviewAgent); ok || err == nil {
			t.Errorf("expected failed review, got %v, %v", ok, err)
		}
	}
}
