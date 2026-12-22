package apicontract

import "net/http"

const SonaEventsPath = "/api/v1/external-widgets/sona_a5x/events"

type Route struct {
	Method string
	Path   string
}

var (
	Live                          = Route{Method: http.MethodGet, Path: "/live"}
	Ready                         = Route{Method: http.MethodGet, Path: "/ready"}
	Metrics                       = Route{Method: http.MethodGet, Path: "/metrics"}
	CompanyCabinetActivation      = Route{Method: http.MethodGet, Path: "/api/v1/company-cabinet/activation"}
	OAuthStart                    = Route{Method: http.MethodGet, Path: "/oauth/amocrm/start"}
	OAuthDisconnect               = Route{Method: http.MethodGet, Path: "/oauth/amocrm/disconnect"}
	OAuthCallback                 = Route{Method: http.MethodGet, Path: "/oauth/amocrm/callback"}
	WebhookReceive                = Route{Method: http.MethodPost, Path: "/hooks/amocrm/v1/{webhookKey}"}
	SonaEvent                     = Route{Method: http.MethodPost, Path: SonaEventsPath}
	SonaPreflight                 = Route{Method: http.MethodOptions, Path: SonaEventsPath}
	DistributionBootstrap         = Route{Method: http.MethodGet, Path: "/api/v1/widget/distribution/bootstrap"}
	DistributionPermissions       = Route{Method: http.MethodPost, Path: "/api/v1/widget/distribution/permissions"}
	WidgetConnection              = Route{Method: http.MethodGet, Path: "/api/v1/widget/connection"}
	WidgetBootstrap               = Route{Method: http.MethodGet, Path: "/api/v1/widget/bootstrap"}
	WidgetPing                    = Route{Method: http.MethodPost, Path: "/api/v1/widget/actions/ping"}
	WidgetLeadSetStatus           = Route{Method: http.MethodPost, Path: "/api/v1/widget/actions/leads/set-status"}
	WidgetLeadStatusRuleConfigure = Route{Method: http.MethodPost, Path: "/api/v1/widget/workflow-rules/lead-status/configure"}
	WidgetJob                     = Route{Method: http.MethodGet, Path: "/api/v1/widget/jobs/{jobID}"}
	ActivityEvent                 = Route{Method: http.MethodGet, Path: "/api/v1/widget/activity/events/{eventID}"}
	ActivityPanel                 = Route{Method: http.MethodGet, Path: "/api/v1/widget/activity/panel"}
	ActivityStatus                = Route{Method: http.MethodGet, Path: "/api/v1/widget/activity/status"}
	ActivitySettings              = Route{Method: http.MethodGet, Path: "/api/v1/widget/activity/settings"}
	ActivityConfigure             = Route{Method: http.MethodPost, Path: "/api/v1/widget/activity/settings"}
	ActivitySync                  = Route{Method: http.MethodPost, Path: "/api/v1/widget/activity/sync"}
	ActivityOperation             = Route{Method: http.MethodGet, Path: "/api/v1/widget/activity/operations/{operationID}"}
	ActivityBrowserSession        = Route{Method: http.MethodPost, Path: "/api/v1/widget/activity/browser-session"}
	ActivityOwnState              = Route{Method: http.MethodGet, Path: "/api/v1/widget/activity/state"}
	ActivityOwnSessions           = Route{Method: http.MethodGet, Path: "/api/v1/widget/activity/sessions"}
	ActivitySessionWrite          = Route{Method: http.MethodPost, Path: "/api/v1/widget/activity/sessions"}
	ActivityOwnTasks              = Route{Method: http.MethodGet, Path: "/api/v1/widget/activity/tasks"}
	ActivityOwnTask               = Route{Method: http.MethodGet, Path: "/api/v1/widget/activity/tasks/{taskID}"}
	ActivityCompleteTask          = Route{Method: http.MethodPost, Path: "/api/v1/widget/activity/tasks/{taskID}/complete"}
	ActivityOwnLead               = Route{Method: http.MethodGet, Path: "/api/v1/widget/activity/leads/{leadID}"}
	ActivityViewSessions          = Route{Method: http.MethodGet, Path: "/api/v1/activity/view/employees/{employeeId}/sessions"}
	ActivityTaskPanel             = Route{Method: http.MethodGet, Path: "/api/v1/activity/task-panel"}
	ActivityTaskPanelSave         = Route{Method: http.MethodPatch, Path: "/api/v1/activity/task-panel"}
	ActivityViewProblems          = Route{Method: http.MethodGet, Path: "/api/v1/activity/view/problems"}
	ActivityViewPanel             = Route{Method: http.MethodGet, Path: "/api/v1/activity/view/panel"}
	ActivityViewRatings           = Route{Method: http.MethodGet, Path: "/api/v1/activity/view/activity"}
	ActivityViewPeriod            = Route{Method: http.MethodGet, Path: "/api/v1/activity/view/period"}
	ActivityViewPeriodDays        = Route{Method: http.MethodGet, Path: "/api/v1/activity/view/employees/{employeeId}/period-days"}
	ActivityViewTimeline          = Route{Method: http.MethodGet, Path: "/api/v1/activity/view/timeline"}
	ActivityViewEmployee          = Route{Method: http.MethodGet, Path: "/api/v1/activity/view/employees/{employeeId}"}
	ActivityViewEvent             = Route{Method: http.MethodGet, Path: "/api/v1/activity/view/events/{eventId}"}
	ActivityConnection            = Route{Method: http.MethodGet, Path: "/api/v1/activity/connection"}
	ActivityManagedPanels         = Route{Method: http.MethodGet, Path: "/api/v1/activity/panels"}
	ActivityManagedPanelCreate    = Route{Method: http.MethodPost, Path: "/api/v1/activity/panels"}
	ActivityManagedPanel          = Route{Method: http.MethodGet, Path: "/api/v1/activity/panels/{panelId}"}
	ActivityManagedPanelPatch     = Route{Method: http.MethodPatch, Path: "/api/v1/activity/panels/{panelId}"}
	ActivityManagedShareLink      = Route{Method: http.MethodPost, Path: "/api/v1/activity/panels/{panelId}/share-link"}
	ActivityManagedEmployees      = Route{Method: http.MethodGet, Path: "/api/v1/activity/employees"}

	Routes = []Route{
		Live,
		CompanyCabinetActivation,
		OAuthStart,
		OAuthCallback,
		OAuthDisconnect,
		WebhookReceive,
		SonaEvent,
		SonaPreflight,
		WidgetConnection,
		WidgetBootstrap,
		DistributionBootstrap,
		DistributionPermissions,
		WidgetPing,
		WidgetLeadSetStatus,
		WidgetLeadStatusRuleConfigure,
		WidgetJob,
		ActivityEvent,
		ActivityPanel,
		ActivityStatus,
		ActivitySettings,
		ActivityConfigure,
		ActivitySync,
		ActivityOperation,
		ActivityOwnState, ActivityOwnSessions, ActivityBrowserSession, ActivitySessionWrite, ActivityViewSessions, ActivityTaskPanel, ActivityTaskPanelSave,
		ActivityOwnTasks, ActivityOwnTask, ActivityCompleteTask, ActivityOwnLead,
		ActivityViewProblems,
		ActivityViewPanel,
		ActivityViewRatings,
		ActivityViewPeriod,
		ActivityViewPeriodDays,
		ActivityViewTimeline,
		ActivityViewEmployee,
		ActivityViewEvent,
		ActivityConnection,
		ActivityManagedPanels,
		ActivityManagedPanelCreate,
		ActivityManagedPanel,
		ActivityManagedPanelPatch,
		ActivityManagedShareLink,
		ActivityManagedEmployees,
	}

	ManagementRoutes = []Route{
		Live,
		Ready,
		Metrics,
	}

	AdminBackend                = Route{Method: http.MethodGet, Path: "/admin/v1/backend"}
	AdminAccounts               = Route{Method: http.MethodGet, Path: "/admin/v1/accounts"}
	AdminAccount                = Route{Method: http.MethodGet, Path: "/admin/v1/accounts/{account_id}"}
	AdminInstallations          = Route{Method: http.MethodGet, Path: "/admin/v1/installations"}
	AdminInstallation           = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}"}
	AdminTaskControlDiagnostics = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/task-control/diagnostics"}
	AdminInstallationJobs       = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/jobs"}
	AdminInstallationAudit      = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/audit"}
	AdminInstallationDeliveries = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/activity/deliveries"}
	AdminIntegrations           = Route{Method: http.MethodGet, Path: "/admin/v1/integrations"}
	AdminExternalWidgets        = Route{Method: http.MethodGet, Path: "/admin/v1/external-widgets"}
	AdminAccountExternalWidgets = Route{Method: http.MethodGet, Path: "/admin/v1/accounts/{account_id}/external-widgets"}
	AdminIntegration            = Route{Method: http.MethodGet, Path: "/admin/v1/integrations/{id}"}
	AdminJobs                   = Route{Method: http.MethodGet, Path: "/admin/v1/jobs"}
	AdminJobsSummary            = Route{Method: http.MethodGet, Path: "/admin/v1/jobs/summary"}
	AdminJob                    = Route{Method: http.MethodGet, Path: "/admin/v1/jobs/{id}"}
	AdminAudit                  = Route{Method: http.MethodGet, Path: "/admin/v1/audit"}
	AdminCommands               = Route{Method: http.MethodPost, Path: "/admin/v1/commands"}
	AdminCommand                = Route{Method: http.MethodGet, Path: "/admin/v1/commands/{id}"}
	AdminCommandRoutes          = []Route{AdminCommands, AdminCommand}

	AdminActivitySettings  = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/activity/settings"}
	AdminActivityStatus    = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/activity/status"}
	AdminActivityOperation = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/activity/operations/{operation_id}"}
	AdminActivityPanels    = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/activity/panels"}
	AdminActivityPanel     = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/activity/panels/{panel_id}"}
	AdminActivityEmployees = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/activity/employees"}
	AdminLeadStatusRules   = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/lead-status/rules"}
	AdminLeadStatusRuns    = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/lead-status/runs"}
	AdminDistribution      = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/distribution"}
	AdminDistributionTrace = Route{Method: http.MethodGet, Path: "/admin/v1/installations/{id}/distribution/trace"}
	AdminStats             = Route{Method: http.MethodGet, Path: "/admin/v1/stats"}
	AdminStatsAccounts     = Route{Method: http.MethodGet, Path: "/admin/v1/stats/accounts"}

	AdminRoutes = []Route{
		AdminBackend,
		AdminAccounts,
		AdminAccount,
		AdminInstallations,
		AdminInstallation,
		AdminTaskControlDiagnostics,
		AdminInstallationJobs,
		AdminInstallationAudit,
		AdminInstallationDeliveries,
		AdminActivitySettings,
		AdminActivityStatus,
		AdminActivityOperation,
		AdminActivityPanels,
		AdminActivityPanel,
		AdminActivityEmployees,
		AdminLeadStatusRules,
		AdminLeadStatusRuns,
		AdminIntegrations,
		AdminExternalWidgets,
		AdminAccountExternalWidgets,
		AdminIntegration,
		AdminJobs,
		AdminJobsSummary,
		AdminJob,
		AdminAudit,
		AdminDistribution,
		AdminDistributionTrace,
		AdminStats,
		AdminStatsAccounts,
	}

	// AdminCRMUsers is served by the worker admin CRM listener
	// (ADMIN_CRM_HTTP_ADDRESS), not the api admin listener: the worker is the
	// only owner of outgoing amoCRM traffic (ADR-0019/0029).
	AdminCRMUsers  = Route{Method: http.MethodGet, Path: "/admin/v1/accounts/{account_id}/crm-users"}
	AdminCRMRoutes = []Route{AdminCRMUsers}
)
