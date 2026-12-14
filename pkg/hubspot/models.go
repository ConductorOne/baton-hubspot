package hubspot

import "strings"

type BaseResource struct {
	Id string `json:"id"`
}

type User struct {
	BaseResource
	Email            string   `json:"email"`
	RoleIDs          []string `json:"roleIds"`
	TeamId           string   `json:"primaryTeamId"`
	SecondaryTeamIDs []string `json:"secondaryTeamIds"`
	SuperAdmin       bool     `json:"superAdmin"`
}

type Team struct {
	BaseResource
	Name             string   `json:"name"`
	UserIDs          []string `json:"userIds"`
	SecondaryUserIDs []string `json:"secondaryUserIds"`
}

type UserObject struct {
	BaseResource
	Properties UserObjectProperties `json:"properties,omitempty"`
}

type UserObjectProperties struct {
	UserId      string `json:"hs_internal_user_id,omitempty"`
	Deactivated string `json:"hs_deactivated,omitempty"`
}

type Account struct {
	Id   int    `json:"portalId"`
	Type string `json:"accountType"`
}

type Role struct {
	BaseResource
	Name string `json:"name"`
}

type InviteUserOptions struct {
	FirstName        string
	LastName         string
	RoleID           string
	PrimaryTeamID    string
	SecondaryTeamIDs []string
	SendWelcomeEmail bool
}

type userInvitePayload struct {
	Email            string   `json:"email"`
	SendWelcomeEmail bool     `json:"sendWelcomeEmail"`
	FirstName        string   `json:"firstName,omitempty"`
	LastName         string   `json:"lastName,omitempty"`
	RoleID           string   `json:"roleId,omitempty"`
	PrimaryTeamID    string   `json:"primaryTeamId,omitempty"`
	SecondaryTeamIDs []string `json:"secondaryTeamIds,omitempty"`
}

func NewRole(id, name string) *Role {
	return &Role{
		BaseResource: BaseResource{
			Id: id,
		},
		Name: name,
	}
}

type Page struct {
	After string `json:"after,omitempty"`
	Link  string `json:"link,omitempty"`
}

type PaginationData struct {
	Next Page `json:"next"`
}

// TeamMemberType is the kind of team membership in the HubSpot Teams API.
type TeamMemberType string

const (
	// TeamMemberTypePrimary is a user's primary team ("DEFAULT" in the Teams API).
	TeamMemberTypePrimary TeamMemberType = "DEFAULT"
	// TeamMemberTypeSecondary is one of a user's secondary teams ("EXTRA" in the Teams API).
	TeamMemberTypeSecondary TeamMemberType = "EXTRA"
)

type addTeamMemberPayload struct {
	UserID string         `json:"userId"`
	Type   TeamMemberType `json:"type"`
}

// ErrorResponse is the error body HubSpot returns on failed requests. Only the fixed codes
// (category, subCategory, errors[].code) and the correlation ID are decoded: HubSpot's
// free-text messages and context can contain user details such as email addresses, so
// they are kept out of connector errors.
type ErrorResponse struct {
	Category      string        `json:"category"`
	SubCategory   string        `json:"subCategory"`
	Errors        []ErrorDetail `json:"errors"`
	CorrelationID string        `json:"correlationId"`
}

// ErrorDetail is one entry of an error body's errors list. Only its code is decoded.
type ErrorDetail struct {
	Code string `json:"code"`
}

// Message implements uhttp.ErrorResponse. The correlation ID lets HubSpot support look up the failed request.
func (e *ErrorResponse) Message() string {
	var parts []string
	if e.Category != "" {
		parts = append(parts, "category: "+e.Category)
	}
	if e.SubCategory != "" {
		parts = append(parts, "subCategory: "+e.SubCategory)
	}
	var errorCodes []string
	for _, d := range e.Errors {
		if d.Code != "" {
			errorCodes = append(errorCodes, d.Code)
		}
	}
	if len(errorCodes) > 0 {
		parts = append(parts, "errors: "+strings.Join(errorCodes, ", "))
	}
	if e.CorrelationID != "" {
		parts = append(parts, "correlationId: "+e.CorrelationID)
	}
	if len(parts) == 0 {
		return "no error details returned"
	}
	return strings.Join(parts, ", ")
}
