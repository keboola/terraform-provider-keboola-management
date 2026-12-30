package keboola

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/keboola/keboola-sdk-go/v2/pkg/keboola/management"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProjectTokenCreate_CanManageDevBranches(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		requested types.Bool
		response  string
		sent      any
		wantError bool
	}{
		{
			name:      "not set",
			requested: types.BoolNull(),
			response:  `{"id": "456", "token": "new-token", "canManageDevBranches": false}`,
			sent:      nil,
		},
		{
			name:      "disabled",
			requested: types.BoolValue(false),
			response:  `{"id": "456", "token": "new-token", "canManageDevBranches": false}`,
			sent:      false,
		},
		{
			name:      "enabled",
			requested: types.BoolValue(true),
			response:  `{"id": "456", "token": "new-token", "canManageDevBranches": true}`,
			sent:      true,
		},
		{
			name:      "enabled and refused",
			requested: types.BoolValue(true),
			response:  `{"id": "456", "token": "new-token", "canManageDevBranches": false}`,
			sent:      true,
			wantError: true,
		},
		{
			name:      "enabled and ignored",
			requested: types.BoolValue(true),
			response:  `{"id": "456", "token": "new-token"}`,
			sent:      true,
			wantError: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/manage/projects/123/tokens", r.URL.Path)
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(tc.response))
			}))
			defer server.Close()

			config := management.NewConfiguration()
			config.Servers = management.ServerConfigurations{{URL: server.URL}}
			r := &projectTokenResource{client: &Client{API: management.NewAPIClient(config)}}

			schemaResp := &fwresource.SchemaResponse{}
			r.Schema(ctx, fwresource.SchemaRequest{}, schemaResp)

			plan := tfsdk.Plan{Schema: schemaResp.Schema}
			require.Empty(t, plan.Set(ctx, &projectTokenResourceModel{
				ID:                    types.StringUnknown(),
				ProjectID:             types.StringValue("123"),
				Description:           types.StringValue("branches"),
				CanManageBuckets:      types.BoolNull(),
				CanReadAllFileUploads: types.BoolNull(),
				CanPurgeTrash:         types.BoolNull(),
				CanManageDevBranches:  tc.requested,
				ExpiresIn:             types.NumberNull(),
				BucketPermissions:     types.MapNull(types.StringType),
				ComponentAccess:       types.ListNull(types.StringType),
				Token:                 types.StringUnknown(),
			}))

			resp := &fwresource.CreateResponse{State: tfsdk.State{
				Schema: schemaResp.Schema,
				Raw:    tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil),
			}}
			r.Create(ctx, fwresource.CreateRequest{Plan: plan}, resp)

			assert.Equal(t, tc.sent, body["canManageDevBranches"])
			assert.Equal(t, tc.wantError, resp.Diagnostics.HasError(), resp.Diagnostics)

			// The token exists on the server even when the create fails, so it must be tracked.
			var state projectTokenResourceModel
			require.Empty(t, resp.State.Get(ctx, &state))
			assert.Equal(t, "456", state.ID.ValueString())
			assert.Equal(t, "new-token", state.Token.ValueString())
		})
	}
}

func TestProjectToken_StateWithoutCanManageDevBranchesGivesEmptyPlan(t *testing.T) {
	t.Parallel()

	prior, planned := planTokenUpdate(t, "null", nil)

	assert.Empty(t, planned.RequiresReplace)
	plannedState, err := planned.PlannedState.Unmarshal(prior.Type())
	require.NoError(t, err)
	diff, err := prior.Diff(plannedState)
	require.NoError(t, err)
	assert.Empty(t, diff)
}

func TestProjectToken_ChangingCanManageDevBranchesReplacesToken(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		state      string
		configured any
	}{
		{name: "enabled on an existing token", state: "null", configured: true},
		{name: "disabled", state: "true", configured: false},
		{name: "removed", state: "true", configured: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, planned := planTokenUpdate(t, tc.state, tc.configured)

			assert.Equal(t,
				[]*tftypes.AttributePath{tftypes.NewAttributePath().WithAttributeName("can_manage_dev_branches")},
				planned.RequiresReplace,
			)
		})
	}
}

// planTokenUpdate plans an existing token whose state holds stateValue (JSON) in can_manage_dev_branches
// and whose configuration holds configured, everything else being unchanged.
func planTokenUpdate(t *testing.T, stateValue string, configured any) (tftypes.Value, *tfprotov6.PlanResourceChangeResponse) {
	t.Helper()
	ctx := context.Background()
	const typeName = "keboola-management_project_token"

	server, err := providerserver.NewProtocol6WithError(New())()
	require.NoError(t, err)
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	require.NoError(t, err)
	valueType := schemas.ResourceSchemas[typeName].ValueType()

	// State as written by provider v0.5.1, which has no can_manage_dev_branches, unless stateValue sets it.
	state := `{
		"id": "456",
		"project_id": "123",
		"description": "branches",
		"can_manage_buckets": true,
		"can_read_all_file_uploads": null,
		"can_purge_trash": null,
		"expires_in": null,
		"bucket_permissions": null,
		"component_access": null,
		"token": "old-token"
	}`
	if stateValue != "null" {
		state = strings.Replace(state, `"token"`, `"can_manage_dev_branches": `+stateValue+`, "token"`, 1)
	}
	upgraded, err := server.UpgradeResourceState(ctx, &tfprotov6.UpgradeResourceStateRequest{
		TypeName: typeName,
		RawState: &tfprotov6.RawState{JSON: []byte(state)},
	})
	require.NoError(t, err)
	require.Empty(t, upgraded.Diagnostics)
	prior, err := upgraded.UpgradedState.Unmarshal(valueType)
	require.NoError(t, err)

	encode := func(change func(map[string]tftypes.Value)) *tfprotov6.DynamicValue {
		copied, err := upgraded.UpgradedState.Unmarshal(valueType)
		require.NoError(t, err)
		attributes := map[string]tftypes.Value{}
		require.NoError(t, copied.As(&attributes))
		attributes["can_manage_dev_branches"] = tftypes.NewValue(tftypes.Bool, configured)
		change(attributes)
		value, err := tfprotov6.NewDynamicValue(valueType, tftypes.NewValue(valueType, attributes))
		require.NoError(t, err)
		return &value
	}

	planned, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         typeName,
		PriorState:       upgraded.UpgradedState,
		ProposedNewState: encode(func(map[string]tftypes.Value) {}),
		// The configuration never holds the computed attributes.
		Config: encode(func(attributes map[string]tftypes.Value) {
			attributes["id"] = tftypes.NewValue(tftypes.String, nil)
			attributes["token"] = tftypes.NewValue(tftypes.String, nil)
		}),
	})
	require.NoError(t, err)
	require.Empty(t, planned.Diagnostics)

	return prior, planned
}
