package connector

import (
	"context"
	"fmt"
	"strings"

	"github.com/conductorone/baton-hubspot/pkg/hubspot"
	v2 "github.com/conductorone/baton-sdk/pb/c1/connector/v2"
	"github.com/conductorone/baton-sdk/pkg/annotations"
	ent "github.com/conductorone/baton-sdk/pkg/types/entitlement"
	grant "github.com/conductorone/baton-sdk/pkg/types/grant"
	rs "github.com/conductorone/baton-sdk/pkg/types/resource"
	"github.com/grpc-ecosystem/go-grpc-middleware/logging/zap/ctxzap"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	primaryMemberEntitlement   = "primary-member"
	secondaryMemberEntitlement = "secondary-member"

	// primaryTeamExclusionGroup groups the primary-member entitlements of every team: a HubSpot
	// user has at most one primary team, so granting a new one replaces the previous one.
	primaryTeamExclusionGroup = "primary-team"
)

type teamResourceType struct {
	resourceType *v2.ResourceType
	client       *hubspot.Client
}

func (t *teamResourceType) ResourceType(_ context.Context) *v2.ResourceType {
	return t.resourceType
}

// Create a new connector resource for an HubSpot Team.
func teamResource(team *hubspot.Team, parentResourceID *v2.ResourceId) (*v2.Resource, error) {
	profile := map[string]interface{}{
		"team_id":   team.Id,
		"team_name": team.Name,
	}

	if len(team.UserIDs) > 0 {
		profile["team_primary_users"] = strings.Join(team.UserIDs, ",")
	}

	if len(team.SecondaryUserIDs) > 0 {
		profile["team_secondary_users"] = strings.Join(team.SecondaryUserIDs, ",")
	}

	resource, err := rs.NewGroupResource(
		team.Name,
		resourceTypeTeam,
		team.Id,
		nil,
		rs.WithResourceProfile(profile),
		rs.WithParentResourceID(parentResourceID),
	)

	if err != nil {
		return nil, err
	}

	return resource, nil
}

func (t *teamResourceType) List(ctx context.Context, parentId *v2.ResourceId, _ rs.SyncOpAttrs) ([]*v2.Resource, *rs.SyncOpResults, error) {
	if parentId == nil {
		return nil, nil, nil
	}

	teams, annos, err := t.client.GetTeams(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("hubspot-connector: failed to list teams: %w", err)
	}

	var rv []*v2.Resource
	for _, team := range teams {
		teamCopy := team

		tResource, err := teamResource(&teamCopy, parentId)
		if err != nil {
			return nil, nil, err
		}

		rv = append(rv, tResource)
	}

	return rv, &rs.SyncOpResults{Annotations: annos}, nil
}

func (t *teamResourceType) Entitlements(_ context.Context, resource *v2.Resource, _ rs.SyncOpAttrs) ([]*v2.Entitlement, *rs.SyncOpResults, error) {
	var rv []*v2.Entitlement
	primaryAssignmentOptions := []ent.EntitlementOption{
		ent.WithGrantableTo(resourceTypeUser),
		ent.WithDisplayName(fmt.Sprintf("%s Team primary member", resource.DisplayName)),
		ent.WithDescription(fmt.Sprintf("Access to %s team in HubSpot", resource.DisplayName)),
		// The same group ID on every team forms one group across all teams (at most one, none allowed).
		ent.WithExclusionGroup(primaryTeamExclusionGroup),
	}
	secondaryAssignmentOptions := []ent.EntitlementOption{
		ent.WithGrantableTo(resourceTypeUser),
		ent.WithDisplayName(fmt.Sprintf("%s Team secondary member", resource.DisplayName)),
		ent.WithDescription(fmt.Sprintf("Access to %s team in HubSpot", resource.DisplayName)),
	}

	rv = append(
		rv,
		ent.NewAssignmentEntitlement(
			resource,
			primaryMemberEntitlement,
			primaryAssignmentOptions...,
		),
		ent.NewAssignmentEntitlement(
			resource,
			secondaryMemberEntitlement,
			secondaryAssignmentOptions...,
		),
	)

	return rv, nil, nil
}

func (t *teamResourceType) Grants(ctx context.Context, resource *v2.Resource, _ rs.SyncOpAttrs) ([]*v2.Grant, *rs.SyncOpResults, error) {
	var primaryUserIDs, secondaryUserIDs []string
	profile := rs.GetProfile(resource)

	primaryUserIDsString, ok := rs.GetProfileStringValue(profile, "team_primary_users")
	if ok {
		primaryUserIDs = strings.Split(primaryUserIDsString, ",")
	}

	secondaryUserIDsString, ok := rs.GetProfileStringValue(profile, "team_secondary_users")
	if ok {
		secondaryUserIDs = strings.Split(secondaryUserIDsString, ",")
	}

	var rv []*v2.Grant
	var annos annotations.Annotations
	for _, id := range primaryUserIDs {
		user, userAnnotations, err := t.client.GetUser(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		annos.Merge(userAnnotations...)
		userResourceId := getUserResourceId(user.Id)
		rv = append(rv, grant.NewGrant(resource, primaryMemberEntitlement, userResourceId))
	}

	for _, id := range secondaryUserIDs {
		user, userAnnotations, err := t.client.GetUser(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		annos.Merge(userAnnotations...)
		userResourceId := getUserResourceId(user.Id)
		rv = append(rv, grant.NewGrant(resource, secondaryMemberEntitlement, userResourceId))
	}

	return rv, &rs.SyncOpResults{Annotations: annos}, nil
}

// teamMemberType maps a team entitlement slug to the Teams API membership type.
func teamMemberType(entitlementSlug string) (hubspot.TeamMemberType, error) {
	switch entitlementSlug {
	case primaryMemberEntitlement:
		return hubspot.TeamMemberTypePrimary, nil
	case secondaryMemberEntitlement:
		return hubspot.TeamMemberTypeSecondary, nil
	default:
		return "", status.Errorf(codes.InvalidArgument, "hubspot-connector: unknown team entitlement %q", entitlementSlug)
	}
}

// hasTeamMembership reports whether the user holds the given membership type on the team.
func hasTeamMembership(user hubspot.User, teamID string, memberType hubspot.TeamMemberType) bool {
	if memberType == hubspot.TeamMemberTypePrimary {
		return user.TeamId == teamID
	}
	return containsTeam(user.SecondaryTeamIDs, teamID)
}

// Grant adds team membership through the Teams API, which leaves the user's permission
// sets untouched. Granting a primary membership moves the user's primary team.
func (t *teamResourceType) Grant(ctx context.Context, principal *v2.Resource, entitlement *v2.Entitlement) ([]*v2.Grant, annotations.Annotations, error) {
	l := ctxzap.Extract(ctx)

	if principal.Id.ResourceType != resourceTypeUser.Id {
		l.Warn(
			"hubspot-connector: only users can be granted team membership",
			zap.String("principal_id", principal.Id.Resource),
			zap.String("principal_type", principal.Id.ResourceType),
		)

		return nil, nil, fmt.Errorf("hubspot-connector: only users can be granted team membership")
	}

	memberType, err := teamMemberType(entitlement.Slug)
	if err != nil {
		return nil, nil, err
	}

	teamID := entitlement.Resource.Id.Resource
	userID := principal.Id.Resource

	// The Teams API accepts duplicate adds, so check first to report GrantAlreadyExists.
	user, _, err := t.client.GetUser(ctx, userID)
	if err != nil {
		return nil, nil, fmt.Errorf("hubspot-connector: failed to get user: %w", err)
	}
	if hasTeamMembership(user, teamID, memberType) {
		return nil, annotations.New(&v2.GrantAlreadyExists{}), nil
	}

	// HubSpot allows one membership per team: a primary member cannot also be a secondary
	// member of the same team, or the reverse. The Teams API rejects this with a 409.
	otherType, otherSlug := hubspot.TeamMemberTypeSecondary, secondaryMemberEntitlement
	if memberType == hubspot.TeamMemberTypeSecondary {
		otherType, otherSlug = hubspot.TeamMemberTypePrimary, primaryMemberEntitlement
	}
	if hasTeamMembership(user, teamID, otherType) {
		return nil, nil, status.Errorf(
			codes.FailedPrecondition,
			"hubspot-connector: user %s already has the %s membership of team %s; HubSpot allows one membership per team, so revoke it before granting %s",
			userID, otherSlug, teamID, entitlement.Slug,
		)
	}

	annos, err := t.client.AddTeamMember(ctx, teamID, userID, memberType)
	if err != nil {
		return nil, nil, fmt.Errorf("hubspot-connector: failed to add user to team: %w", err)
	}

	// A new primary team replaces the previous one. Report the replaced grant so ConductorOne
	// marks it revoked now instead of showing both primary teams until the next sync.
	if memberType == hubspot.TeamMemberTypePrimary && user.TeamId != "" {
		annos.Update(grant.NewGrantReplaced(replacedPrimaryTeamGrantID(user.TeamId, userID)))
	}

	return nil, annos, nil
}

// replacedPrimaryTeamGrantID returns the ID the sync gives the user's primary-member grant on
// the given team, which is the ID ConductorOne matches a GrantReplaced annotation against.
func replacedPrimaryTeamGrantID(teamID, userID string) string {
	team := &v2.Resource{Id: &v2.ResourceId{ResourceType: resourceTypeTeam.Id, Resource: teamID}}
	return grant.NewGrant(team, primaryMemberEntitlement, getUserResourceId(userID)).GetId()
}

// Revoke removes team membership through the Teams API, which leaves the user's
// permission sets untouched.
func (t *teamResourceType) Revoke(ctx context.Context, grant *v2.Grant) (annotations.Annotations, error) {
	l := ctxzap.Extract(ctx)

	principal := grant.Principal
	entitlement := grant.Entitlement

	if principal.Id.ResourceType != resourceTypeUser.Id {
		l.Debug(
			"hubspot-connector: only users can have team membership revoked",
			zap.String("principal_id", principal.Id.Resource),
			zap.String("principal_type", principal.Id.ResourceType),
		)

		return nil, fmt.Errorf("hubspot-connector: only users can have team membership revoked")
	}

	memberType, err := teamMemberType(entitlement.Slug)
	if err != nil {
		return nil, err
	}

	teamID := entitlement.Resource.Id.Resource
	userID := principal.Id.Resource

	// The Teams API accepts removing a missing membership, so check first to report GrantAlreadyRevoked.
	user, _, err := t.client.GetUser(ctx, userID)
	if err != nil {
		// A deleted user holds no memberships; Delete and Revoke can run in either order.
		if status.Code(err) == codes.NotFound {
			return annotations.New(&v2.GrantAlreadyRevoked{}), nil
		}
		return nil, fmt.Errorf("hubspot-connector: failed to get user: %w", err)
	}
	if !hasTeamMembership(user, teamID, memberType) {
		return annotations.New(&v2.GrantAlreadyRevoked{}), nil
	}

	annos, err := t.client.RemoveTeamMember(ctx, teamID, userID, memberType)
	if err != nil {
		return nil, fmt.Errorf("hubspot-connector: failed to remove user from team: %w", err)
	}

	return annos, nil
}

func teamBuilder(client *hubspot.Client) *teamResourceType {
	return &teamResourceType{
		resourceType: resourceTypeTeam,
		client:       client,
	}
}
