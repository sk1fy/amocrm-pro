package services

import "github.com/sk1fy/amocrm-pro/internal/apicontract"

// Component describes a statically registered service. Version is the wire
// contract version; ProductVersion is the feature release (Activity v0).
// A product capability and a transport contract version are separate concepts.
type Component struct {
	Code           string              `json:"service_code"`
	Version        string              `json:"contract_version"`
	ProductVersion string              `json:"product_version,omitempty"`
	MigrationOwner string              `json:"migration_owner"`
	Dependencies   []string            `json:"dependencies"`
	Modes          []string            `json:"supported_modes"`
	Requirement    string              `json:"requirement"`
	MaxConnections int                 `json:"default_max_connections"`
	Concurrency    int                 `json:"default_workers"`
	Health         string              `json:"health"`
	HTTPRoutes     []apicontract.Route `json:"http_routes,omitempty"`
	RPCs           []string            `json:"rpcs"`
}

func Components() []Component {
	components := []Component{
		{Code: Workforce, Version: "v1", ProductVersion: "v1", MigrationOwner: "workforce", Dependencies: []string{"core-policy", "oauth"}, Modes: []string{"embedded", "grpc"}, Requirement: "independent workforce-schedule or workforce-distribution entitlement and current amoCRM actor", MaxConnections: 5, Concurrency: 1, Health: "/components/workforce/ready", HTTPRoutes: apicontract.WorkforceRoutes(), RPCs: []string{"Bootstrap", "References", "Save", "Ingest"}},
		{Code: LeadDistribution, Version: "v1", ProductVersion: "v1-connection", MigrationOwner: "core", Dependencies: []string{"gateway", "oauth", "team-os-backend"}, Modes: []string{"embedded-worker"}, Requirement: "explicit capability; confirmed company binding; scoped signed service identity or verified widget principal; current resource ACL", MaxConnections: 0, Health: "/components/distribution/ready", HTTPRoutes: []apicontract.Route{apicontract.DistributionBootstrap, apicontract.DistributionPermissions}},
		{Code: Activity, Version: "v1", MigrationOwner: "activity", Dependencies: []string{CRMEvents, "gateway", "core-policy"}, Modes: []string{"embedded", "grpc"}, Requirement: "activity capability and installation pilot; current active employee for own sessions and own amoCRM tasks; current server-confirmed admin for widget management; viewer and operator principals for share panels", MaxConnections: 3, Health: "/ready", HTTPRoutes: []apicontract.Route{apicontract.ActivityPanel, apicontract.ActivitySettings, apicontract.ActivityConfigure, apicontract.ActivityOwnState, apicontract.ActivityOwnSessions, apicontract.ActivityBrowserSession, apicontract.ActivitySessionWrite, apicontract.ActivityOwnTasks, apicontract.ActivityOwnTask, apicontract.ActivityCompleteTask, apicontract.ActivityOwnLead, apicontract.ActivityViewSessions, apicontract.ActivityTaskPanel, apicontract.ActivityTaskPanelSave, apicontract.ActivityViewProblems, apicontract.ActivityViewPanel, apicontract.ActivityViewRatings, apicontract.ActivityViewPeriod, apicontract.ActivityViewPeriodDays, apicontract.ActivityViewTimeline, apicontract.ActivityViewEmployee, apicontract.ActivityViewEvent, apicontract.ActivityManagedPanels, apicontract.ActivityManagedPanelCreate, apicontract.ActivityManagedPanel, apicontract.ActivityManagedPanelPatch, apicontract.ActivityManagedShareLink, apicontract.ActivityManagedEmployees}, RPCs: []string{"GetPanel", "GetSettings", "Configure", "OperationStatus", "ResolveShare", "CreatePanel", "ListPanels", "GetManagedPanel", "PatchPanel", "RotateShareLink", "ListEmployees", "OwnActivityState", "OwnSessions", "ApplySession", "OwnTasks", "OwnTask", "CompleteOwnTask", "OwnLead", "ViewSessions", "TaskPanel", "SaveTaskPanel", "ViewProblems", "ViewPanel", "ViewActivityRatings", "ViewActivityPeriod", "ViewActivityPeriodDays", "ViewTimeline", "ViewEmployee", "ViewEvent"}},
		{Code: CRMEvents, Version: "v1", MigrationOwner: "crm-events", Dependencies: []string{"gateway", "core-policy"}, Modes: []string{"embedded", "grpc"}, Requirement: "current source and consumer admission", MaxConnections: 5, Concurrency: 2, Health: "/ready", HTTPRoutes: []apicontract.Route{apicontract.ActivityStatus, apicontract.ActivitySync, apicontract.ActivityOperation, apicontract.ActivityEvent}, RPCs: []string{"Apply", "QueryEvents", "GetEvent", "Status", "OperationStatus"}},
		{Code: "gateway", Version: "v1", MigrationOwner: "core", Dependencies: []string{"core-policy", "oauth"}, Modes: []string{"embedded", "grpc"}, Requirement: "one active outbound budget owner; shares Core worker pool; bootstrap account restricted to Core identity", MaxConnections: 6, Health: "/ready", RPCs: []string{"Events", "Users", "Notes", "Tasks", "Pipelines", "CustomFields", "Entities", "OwnTasks", "OwnTask", "CompleteOwnTask", "OwnLead", "CoreBootstrap.GetAccount"}},
	}
	for i := range components {
		if components[i].Code == Activity || components[i].Code == CRMEvents {
			components[i].ProductVersion = "v0"
		}
	}
	return components
}

func Describe(code string) (Component, bool) {
	for _, c := range Components() {
		if c.Code == code {
			return c, true
		}
	}
	return Component{}, false
}
