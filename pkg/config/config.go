package config

import (
	"github.com/conductorone/baton-sdk/pkg/field"
)

var (
	TokenField = field.StringField(
		"token",
		field.WithDisplayName("Access Token"),
		field.WithDescription("The HubSpot service key (or legacy private app access token) used to connect to the HubSpot API. ($BATON_TOKEN)"),
		field.WithRequired(true),
		field.WithIsSecret(true),
	)
	UserStatusField = field.BoolField(
		"user-status",
		field.WithDisplayName("User status"),
		field.WithDescription("Enables user status syncing. WARNING: Additional token scope needed: 'crm.objects.users.read'. ($BATON_USER_STATUS)"),
		field.WithDefaultValue(false),
	)
	BaseURLField = field.StringField(
		"base-url",
		field.WithDescription("Override the HubSpot API URL (for testing)"),
		field.WithHidden(true),
		field.WithExportTarget(field.ExportTargetCLIOnly),
	)
)

//go:generate go run ./gen
var Config = field.NewConfiguration(
	[]field.SchemaField{TokenField, UserStatusField, BaseURLField},
	field.WithConnectorDisplayName("HubSpot"),
	field.WithHelpUrl("/docs/baton/hubspot"),
	field.WithIconUrl("/static/app-icons/hubspot.svg"),
)
