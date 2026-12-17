package connector

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/conductorone/baton-hubspot/pkg/hubspot"
	v2 "github.com/conductorone/baton-sdk/pb/c1/connector/v2"
	"github.com/conductorone/baton-sdk/pkg/annotations"
	rs "github.com/conductorone/baton-sdk/pkg/types/resource"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type recordedRequest struct {
	Method string
	Path   string
	Query  string
	Body   string
}

// fakeHubSpot serves a single user from the user-provisioning API and records every
// request, so tests can assert which write calls the connector made.
type fakeHubSpot struct {
	mu       sync.Mutex
	user     hubspot.User
	requests []recordedRequest
	// failWrites makes every non-GET request fail with a HubSpot error body.
	failWrites bool
	// failReads makes every GET request fail with a 403 and a HubSpot error body.
	failReads bool
}

// writeErrorBody is a HubSpot error body whose free-text fields name the user, so tests can
// check that only the fixed codes reach connector errors.
const writeErrorBody = `{"status":"error",` +
	`"message":"This app hasn't been granted all required scopes to make this call.",` +
	`"correlationId":"abc-123","category":"MISSING_SCOPES","subCategory":"TeamMembers.MISSING_SCOPES",` +
	`"errors":[{"code":"MISSING_SCOPE","message":"user@example.com is missing a scope","context":{"email":["user@example.com"]}}],` +
	`"context":{"email":["user@example.com"]}}`

func (f *fakeHubSpot) handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, recordedRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(body)})

	w.Header().Set("Content-Type", "application/json")
	if f.failReads && r.Method == http.MethodGet {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"status":"error","correlationId":"abc-123","category":"MISSING_SCOPES"}`))
		return
	}
	if f.failWrites && r.Method != http.MethodGet {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(writeErrorBody))
		return
	}

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/settings/users/2026-03/"+f.user.Id:
		_ = json.NewEncoder(w).Encode(f.user)
	case r.Method == http.MethodPut && r.URL.Path == "/settings/users/2026-03/"+f.user.Id:
		_ = json.NewEncoder(w).Encode(f.user)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/settings/teams/2026-09/"):
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(body)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/settings/teams/2026-09/"):
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"status":"error","message":"not found"}`))
	}
}

// setUser replaces the user the fake serves, as if it changed in HubSpot.
func (f *fakeHubSpot) setUser(user hubspot.User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.user = user
}

// writes returns the recorded requests other than GETs.
func (f *fakeHubSpot) writes() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var rv []recordedRequest
	for _, r := range f.requests {
		if r.Method != http.MethodGet {
			rv = append(rv, r)
		}
	}
	return rv
}

func newFakeClient(t *testing.T, user hubspot.User) (*hubspot.Client, *fakeHubSpot) {
	t.Helper()
	fake := &fakeHubSpot{user: user}
	srv := httptest.NewServer(http.HandlerFunc(fake.handler))
	t.Cleanup(srv.Close)
	client, err := hubspot.NewClient("test-token", srv.Client(), srv.URL+"/")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client, fake
}

func testUser(roleIDs []string, primaryTeam string, secondaryTeams []string) hubspot.User {
	return hubspot.User{
		BaseResource:     hubspot.BaseResource{Id: "100"},
		Email:            "user@example.com",
		RoleIDs:          roleIDs,
		TeamId:           primaryTeam,
		SecondaryTeamIDs: secondaryTeams,
	}
}

func userPrincipal(id string) *v2.Resource {
	return &v2.Resource{Id: &v2.ResourceId{ResourceType: resourceTypeUser.Id, Resource: id}}
}

func teamEntitlement(teamID, slug string) *v2.Entitlement {
	return &v2.Entitlement{
		Slug:     slug,
		Resource: &v2.Resource{Id: &v2.ResourceId{ResourceType: resourceTypeTeam.Id, Resource: teamID}},
	}
}

func roleEntitlement(roleID string) *v2.Entitlement {
	return &v2.Entitlement{
		Slug:     roleMembership,
		Resource: &v2.Resource{Id: &v2.ResourceId{ResourceType: resourceTypeRole.Id, Resource: roleID}},
	}
}

func assertGrantAlreadyExists(t *testing.T, annos annotations.Annotations) {
	t.Helper()
	if !annos.Contains(&v2.GrantAlreadyExists{}) {
		t.Fatalf("expected GrantAlreadyExists annotation, got %v", annos)
	}
}

func assertGrantAlreadyRevoked(t *testing.T, annos annotations.Annotations) {
	t.Helper()
	if !annos.Contains(&v2.GrantAlreadyRevoked{}) {
		t.Fatalf("expected GrantAlreadyRevoked annotation, got %v", annos)
	}
}

func assertCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %s, got nil", want)
	}
	if got := status.Code(err); got != want {
		t.Fatalf("expected code %s, got %s (%v)", want, got, err)
	}
}

func assertSingleWrite(t *testing.T, fake *fakeHubSpot, want recordedRequest) {
	t.Helper()
	writes := fake.writes()
	if len(writes) != 1 {
		t.Fatalf("expected exactly 1 write request, got %d: %+v", len(writes), writes)
	}
	got := writes[0]
	if got.Method != want.Method || got.Path != want.Path || got.Query != want.Query {
		t.Fatalf("unexpected write request:\n got  %s %s?%s\n want %s %s?%s", got.Method, got.Path, got.Query, want.Method, want.Path, want.Query)
	}
	if want.Body != "" && strings.TrimSpace(got.Body) != want.Body {
		t.Fatalf("unexpected request body:\n got  %s\n want %s", got.Body, want.Body)
	}
}

func assertNoWrites(t *testing.T, fake *fakeHubSpot) {
	t.Helper()
	if writes := fake.writes(); len(writes) != 0 {
		t.Fatalf("expected no write requests, got %+v", writes)
	}
}

func TestTeamGrantUsesTeamsAPI(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name     string
		slug     string
		wantBody string
	}{
		{"primary", primaryMemberEntitlement, `{"userId":"100","type":"DEFAULT"}`},
		{"secondary", secondaryMemberEntitlement, `{"userId":"100","type":"EXTRA"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A user with two permission sets: the team change must not touch them.
			client, fake := newFakeClient(t, testUser([]string{"1", "2"}, "", nil))

			_, annos, err := teamBuilder(client).Grant(ctx, userPrincipal("100"), teamEntitlement("10", tt.slug))
			if err != nil {
				t.Fatalf("Grant: %v", err)
			}
			if annos.Contains(&v2.GrantAlreadyExists{}) {
				t.Fatalf("unexpected GrantAlreadyExists")
			}
			assertSingleWrite(t, fake, recordedRequest{Method: http.MethodPost, Path: "/settings/teams/2026-09/10/members", Body: tt.wantBody})
		})
	}
}

func TestTeamGrantAlreadyMember(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name string
		user hubspot.User
		slug string
	}{
		{"primary", testUser(nil, "10", nil), primaryMemberEntitlement},
		{"secondary", testUser(nil, "", []string{"9", "10"}), secondaryMemberEntitlement},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, fake := newFakeClient(t, tt.user)

			_, annos, err := teamBuilder(client).Grant(ctx, userPrincipal("100"), teamEntitlement("10", tt.slug))
			if err != nil {
				t.Fatalf("Grant: %v", err)
			}
			assertGrantAlreadyExists(t, annos)
			assertNoWrites(t, fake)
		})
	}
}

func TestTeamGrantConflictingMembership(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name string
		user hubspot.User
		slug string
	}{
		{"primary while secondary", testUser(nil, "", []string{"10"}), primaryMemberEntitlement},
		{"secondary while primary", testUser(nil, "10", nil), secondaryMemberEntitlement},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, fake := newFakeClient(t, tt.user)

			_, _, err := teamBuilder(client).Grant(ctx, userPrincipal("100"), teamEntitlement("10", tt.slug))
			assertCode(t, err, codes.FailedPrecondition)
			assertNoWrites(t, fake)
		})
	}
}

func TestTeamRevokeUsesTeamsAPI(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name      string
		user      hubspot.User
		slug      string
		wantQuery string
	}{
		{"primary", testUser([]string{"1", "2"}, "10", nil), primaryMemberEntitlement, ""},
		{"secondary", testUser([]string{"1", "2"}, "", []string{"10", "11"}), secondaryMemberEntitlement, "type=EXTRA"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, fake := newFakeClient(t, tt.user)

			g := &v2.Grant{Principal: userPrincipal("100"), Entitlement: teamEntitlement("10", tt.slug)}
			annos, err := teamBuilder(client).Revoke(ctx, g)
			if err != nil {
				t.Fatalf("Revoke: %v", err)
			}
			if annos.Contains(&v2.GrantAlreadyRevoked{}) {
				t.Fatalf("unexpected GrantAlreadyRevoked")
			}
			assertSingleWrite(t, fake, recordedRequest{Method: http.MethodDelete, Path: "/settings/teams/2026-09/10/members/100", Query: tt.wantQuery})
		})
	}
}

func TestTeamRevokeNotMember(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name string
		user hubspot.User
		slug string
	}{
		// Primary of another team, and secondary of team 10: neither is a primary membership of 10.
		{"primary", testUser(nil, "11", []string{"10"}), primaryMemberEntitlement},
		// Primary of team 10 is not a secondary membership of 10.
		{"secondary", testUser(nil, "10", []string{"11"}), secondaryMemberEntitlement},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, fake := newFakeClient(t, tt.user)

			g := &v2.Grant{Principal: userPrincipal("100"), Entitlement: teamEntitlement("10", tt.slug)}
			annos, err := teamBuilder(client).Revoke(ctx, g)
			if err != nil {
				t.Fatalf("Revoke: %v", err)
			}
			assertGrantAlreadyRevoked(t, annos)
			assertNoWrites(t, fake)
		})
	}
}

func TestRoleGrant(t *testing.T) {
	ctx := context.Background()

	t.Run("replaces a single role", func(t *testing.T) {
		client, fake := newFakeClient(t, testUser([]string{"1"}, "", nil))
		_, annos, err := roleBuilder(client).Grant(ctx, userPrincipal("100"), roleEntitlement("2"))
		if err != nil {
			t.Fatalf("Grant: %v", err)
		}
		if annos.Contains(&v2.GrantAlreadyExists{}) {
			t.Fatalf("unexpected GrantAlreadyExists")
		}
		assertSingleWrite(t, fake, recordedRequest{Method: http.MethodPut, Path: "/settings/users/2026-03/100", Body: `{"roleId":"2"}`})
	})

	t.Run("user without roles", func(t *testing.T) {
		client, fake := newFakeClient(t, testUser(nil, "", nil))
		if _, _, err := roleBuilder(client).Grant(ctx, userPrincipal("100"), roleEntitlement("2")); err != nil {
			t.Fatalf("Grant: %v", err)
		}
		assertSingleWrite(t, fake, recordedRequest{Method: http.MethodPut, Path: "/settings/users/2026-03/100", Body: `{"roleId":"2"}`})
	})

	t.Run("already has role", func(t *testing.T) {
		// Holding the role among several still means the grant exists; nothing to change.
		client, fake := newFakeClient(t, testUser([]string{"1", "2"}, "", nil))
		_, annos, err := roleBuilder(client).Grant(ctx, userPrincipal("100"), roleEntitlement("2"))
		if err != nil {
			t.Fatalf("Grant: %v", err)
		}
		assertGrantAlreadyExists(t, annos)
		assertNoWrites(t, fake)
	})

	t.Run("refuses to drop other permission sets", func(t *testing.T) {
		client, fake := newFakeClient(t, testUser([]string{"1", "2"}, "", nil))
		_, _, err := roleBuilder(client).Grant(ctx, userPrincipal("100"), roleEntitlement("3"))
		assertCode(t, err, codes.FailedPrecondition)
		assertNoWrites(t, fake)
	})
}

func TestRoleRevoke(t *testing.T) {
	ctx := context.Background()

	revoke := func(client *hubspot.Client, roleID string) (annotations.Annotations, error) {
		return roleBuilder(client).Revoke(ctx, &v2.Grant{Principal: userPrincipal("100"), Entitlement: roleEntitlement(roleID)})
	}

	t.Run("clears the only role", func(t *testing.T) {
		client, fake := newFakeClient(t, testUser([]string{"1"}, "", nil))
		annos, err := revoke(client, "1")
		if err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		if annos.Contains(&v2.GrantAlreadyRevoked{}) {
			t.Fatalf("unexpected GrantAlreadyRevoked")
		}
		assertSingleWrite(t, fake, recordedRequest{Method: http.MethodPut, Path: "/settings/users/2026-03/100", Body: `{}`})
	})

	t.Run("role not held", func(t *testing.T) {
		// Must not clear the user's other role.
		client, fake := newFakeClient(t, testUser([]string{"1"}, "", nil))
		annos, err := revoke(client, "2")
		if err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		assertGrantAlreadyRevoked(t, annos)
		assertNoWrites(t, fake)
	})

	t.Run("refuses to clear other permission sets", func(t *testing.T) {
		client, fake := newFakeClient(t, testUser([]string{"1", "2"}, "", nil))
		_, err := revoke(client, "1")
		assertCode(t, err, codes.FailedPrecondition)
		assertNoWrites(t, fake)
	})
}

func TestErrorOmitsHubSpotFreeTextMessage(t *testing.T) {
	ctx := context.Background()
	client, fake := newFakeClient(t, testUser(nil, "", nil))
	fake.failWrites = true

	_, _, err := teamBuilder(client).Grant(ctx, userPrincipal("100"), teamEntitlement("10", secondaryMemberEntitlement))
	assertCode(t, err, codes.PermissionDenied)
	for _, want := range []string{
		"category: MISSING_SCOPES",
		"subCategory: TeamMembers.MISSING_SCOPES",
		"errors: MISSING_SCOPE",
		"correlationId: abc-123",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err.Error(), want)
		}
	}
	// HubSpot's free-text messages and context can contain user details, so they must not be included.
	for _, unwanted := range []string{"granted all required scopes", "user@example.com"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Errorf("error %q includes %q from HubSpot's free text", err.Error(), unwanted)
		}
	}
}

func TestTeamEntitlementsHaveNoExclusionGroup(t *testing.T) {
	// An exclusion group shared by every team's entitlement would exceed the SDK's per-group
	// entitlement cap on portals with many teams and fail every sync.
	ctx := context.Background()
	parent := &v2.ResourceId{ResourceType: resourceTypeAccount.Id, Resource: "1"}

	res, err := teamResource(&hubspot.Team{BaseResource: hubspot.BaseResource{Id: "10"}, Name: "Team 10"}, parent)
	if err != nil {
		t.Fatalf("teamResource: %v", err)
	}
	ents, _, err := (&teamResourceType{resourceType: resourceTypeTeam}).Entitlements(ctx, res, rs.SyncOpAttrs{})
	if err != nil {
		t.Fatalf("Entitlements: %v", err)
	}
	for _, e := range ents {
		entAnnos := annotations.Annotations(e.GetAnnotations())
		if entAnnos.Contains(&v2.EntitlementExclusionGroup{}) {
			t.Errorf("%s entitlement has an exclusion group", e.GetSlug())
		}
	}
}

func TestRevokeDeletedUser(t *testing.T) {
	ctx := context.Background()
	// The fake returns 404 for any user other than 100, as HubSpot does for a deleted user.
	deleted := userPrincipal("999")

	t.Run("team", func(t *testing.T) {
		client, fake := newFakeClient(t, testUser(nil, "10", nil))
		annos, err := teamBuilder(client).Revoke(ctx, &v2.Grant{Principal: deleted, Entitlement: teamEntitlement("10", primaryMemberEntitlement)})
		if err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		assertGrantAlreadyRevoked(t, annos)
		assertNoWrites(t, fake)
	})

	t.Run("role", func(t *testing.T) {
		client, fake := newFakeClient(t, testUser([]string{"1"}, "", nil))
		annos, err := roleBuilder(client).Revoke(ctx, &v2.Grant{Principal: deleted, Entitlement: roleEntitlement("1")})
		if err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		assertGrantAlreadyRevoked(t, annos)
		assertNoWrites(t, fake)
	})
}

func TestRevokeUserLookupFailure(t *testing.T) {
	ctx := context.Background()

	t.Run("team", func(t *testing.T) {
		client, fake := newFakeClient(t, testUser(nil, "10", nil))
		fake.failReads = true
		_, err := teamBuilder(client).Revoke(ctx, &v2.Grant{Principal: userPrincipal("100"), Entitlement: teamEntitlement("10", primaryMemberEntitlement)})
		assertCode(t, err, codes.PermissionDenied)
		assertNoWrites(t, fake)
	})

	t.Run("role", func(t *testing.T) {
		client, fake := newFakeClient(t, testUser([]string{"1"}, "", nil))
		fake.failReads = true
		_, err := roleBuilder(client).Revoke(ctx, &v2.Grant{Principal: userPrincipal("100"), Entitlement: roleEntitlement("1")})
		assertCode(t, err, codes.PermissionDenied)
		assertNoWrites(t, fake)
	})
}

func TestTeamUnknownEntitlement(t *testing.T) {
	ctx := context.Background()
	client, fake := newFakeClient(t, testUser(nil, "10", nil))

	_, _, err := teamBuilder(client).Grant(ctx, userPrincipal("100"), teamEntitlement("10", "owner"))
	assertCode(t, err, codes.InvalidArgument)

	_, err = teamBuilder(client).Revoke(ctx, &v2.Grant{Principal: userPrincipal("100"), Entitlement: teamEntitlement("10", "owner")})
	assertCode(t, err, codes.InvalidArgument)
	assertNoWrites(t, fake)
}

// The client caches GET responses, and the SDK clears that cache only after a sync. Grant and
// revoke must read the user's current state, not one cached before an earlier change.
func TestProvisioningIgnoresCachedUser(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name      string
		cached    hubspot.User
		current   hubspot.User
		provision func(client *hubspot.Client) (annotations.Annotations, error)
		wantWrite recordedRequest
	}{
		{
			name:    "role grant",
			cached:  testUser([]string{"2"}, "", nil),
			current: testUser([]string{"1"}, "", nil),
			provision: func(client *hubspot.Client) (annotations.Annotations, error) {
				_, annos, err := roleBuilder(client).Grant(ctx, userPrincipal("100"), roleEntitlement("2"))
				return annos, err
			},
			wantWrite: recordedRequest{Method: http.MethodPut, Path: "/settings/users/2026-03/100"},
		},
		{
			name:    "role revoke",
			cached:  testUser(nil, "", nil),
			current: testUser([]string{"2"}, "", nil),
			provision: func(client *hubspot.Client) (annotations.Annotations, error) {
				return roleBuilder(client).Revoke(ctx, &v2.Grant{Principal: userPrincipal("100"), Entitlement: roleEntitlement("2")})
			},
			wantWrite: recordedRequest{Method: http.MethodPut, Path: "/settings/users/2026-03/100"},
		},
		{
			name:    "team grant",
			cached:  testUser(nil, "", []string{"10"}),
			current: testUser(nil, "", nil),
			provision: func(client *hubspot.Client) (annotations.Annotations, error) {
				_, annos, err := teamBuilder(client).Grant(ctx, userPrincipal("100"), teamEntitlement("10", secondaryMemberEntitlement))
				return annos, err
			},
			wantWrite: recordedRequest{Method: http.MethodPost, Path: "/settings/teams/2026-09/10/members"},
		},
		{
			name:    "team revoke",
			cached:  testUser(nil, "", nil),
			current: testUser(nil, "", []string{"10"}),
			provision: func(client *hubspot.Client) (annotations.Annotations, error) {
				return teamBuilder(client).Revoke(ctx, &v2.Grant{Principal: userPrincipal("100"), Entitlement: teamEntitlement("10", secondaryMemberEntitlement)})
			},
			wantWrite: recordedRequest{Method: http.MethodDelete, Path: "/settings/teams/2026-09/10/members/100", Query: "type=EXTRA"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, fake := newFakeClient(t, tt.cached)
			// Cache the old state, as a sync or an earlier grant would.
			if _, _, err := client.GetUser(ctx, "100"); err != nil {
				t.Fatalf("GetUser: %v", err)
			}
			fake.setUser(tt.current)

			annos, err := tt.provision(client)
			if err != nil {
				t.Fatalf("provision: %v", err)
			}
			if annos.Contains(&v2.GrantAlreadyExists{}) || annos.Contains(&v2.GrantAlreadyRevoked{}) {
				t.Fatalf("acted on the cached user: got %v", annos)
			}
			assertSingleWrite(t, fake, tt.wantWrite)
		})
	}
}
