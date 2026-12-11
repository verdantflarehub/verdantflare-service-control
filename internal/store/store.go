package store

import (
	"context"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

type Repository interface {
	CenterContext(context.Context, string) (domain.CenterContext, error)
	SetActiveOrganization(context.Context, string, string) (domain.CenterContext, error)
	ActiveOrganization(context.Context, string) (domain.Organization, []string, string, error)
	Organization(context.Context, string) (domain.Organization, error)
	UpdateOrganization(context.Context, string, domain.Organization) (domain.Organization, error)

	ListApps(context.Context, string) ([]domain.App, error)
	GetApp(context.Context, string, string) (domain.App, error)

	ListExperienceSessions(context.Context, string) ([]domain.ExperienceSession, error)
	CreateExperienceSession(context.Context, string, string, domain.App, string, time.Duration, int) (domain.ExperienceSession, error)
	CloseExperienceSession(context.Context, string, string) (domain.ExperienceSession, error)
	ListModelExperienceRuns(context.Context, string, string) ([]domain.ModelExperienceRun, error)
	GetModelExperienceRun(context.Context, string, string, string) (domain.ModelExperienceRun, error)
	FindModelExperienceRunByRequestID(context.Context, string, string) (domain.ModelExperienceRun, bool, error)
	CreateModelExperienceRun(context.Context, domain.ModelExperienceRun) (domain.ModelExperienceRun, bool, error)
	FinishModelExperienceRun(context.Context, string, string, string, string, string, string, int, int, int, *int) (domain.ModelExperienceRun, error)
	SweepModelExperienceRuns(context.Context, time.Time) error

	ListAPIKeys(context.Context, string) ([]domain.APIKey, error)
	CreateAPIKey(context.Context, string, domain.APIKey) (domain.APIKey, error)
	RevokeAPIKey(context.Context, string, string) error
	ListModels(context.Context, string) ([]domain.Model, error)
	ListAPITasks(context.Context, string) ([]domain.APITask, error)
	Usage(context.Context, string) (domain.UsageSummary, error)

	ListMembers(context.Context, string) ([]domain.Member, error)
	BoundLoginSubjects(context.Context) (map[string]bool, error)
	BindLoginUser(context.Context, string, string, string, string) (domain.Member, error)
	TransferLoginUser(context.Context, string, string, string, string, string) (domain.Member, error)
	AddMember(context.Context, string, domain.Member) (domain.Member, error)
	UpdateMember(context.Context, string, string, string, string, string) (domain.Member, error)
	Billing(context.Context, string) (domain.BillingSummary, error)

	ListReleases(context.Context) ([]domain.Release, error)
	ListManagedApps(context.Context) ([]domain.App, error)
	ListOperationsOrganizations(context.Context) ([]domain.OperationsOrganization, error)
	CreateManagedApp(context.Context, domain.App) (domain.ManagedApp, error)
	ManagedApp(context.Context, string) (domain.ManagedApp, error)
	UpdateManagedApp(context.Context, string, domain.App) (domain.ManagedApp, error)
	UpdateManagedAppIfRevision(context.Context, string, domain.App, int) (domain.ManagedApp, error)
	CreateAppVersion(context.Context, domain.AppVersion) (domain.AppVersion, error)
	ListAppVersions(context.Context, string) ([]domain.AppVersion, error)
	AppVersion(context.Context, string, string) (domain.AppVersion, error)
	RefreshAppVersionStudio(context.Context, string, string, string, *domain.AppVersionStudio) (domain.AppVersion, error)
	ListStudioCapabilityPolicies(context.Context) ([]domain.StudioCapabilityPolicy, error)
	StudioCapabilityPolicy(context.Context, string) (domain.StudioCapabilityPolicy, bool, error)
	UpsertStudioCapabilityPolicy(context.Context, domain.StudioCapabilityPolicy, string) (domain.StudioCapabilityPolicy, error)
	ListStudioCapabilityPolicyAudit(context.Context, string) ([]domain.StudioCapabilityPolicyAuditEvent, error)
	CreateStationTestGrant(context.Context, domain.StationTestGrant) (domain.StationTestGrant, error)
	ListStationTestGrants(context.Context, string) ([]domain.StationTestGrant, error)
	StationTestGrantsForStation(context.Context, string) ([]domain.StationTestGrant, error)
	RevokeStationTestGrant(context.Context, string, string, string) (domain.StationTestGrant, error)
	PublicCatalog(context.Context) (domain.PublicCatalog, error)
	ListSkillEntries(context.Context) ([]domain.SkillCatalogEntry, error)
	SkillEntry(context.Context, string) (domain.SkillCatalogEntry, error)
	CreateSkillEntry(context.Context, domain.SkillCatalogEntry, string, string) (domain.SkillCatalogEntry, error)
	UpdateSkillEntryCAS(context.Context, string, int, domain.SkillCatalogEntry, string, string) (domain.SkillCatalogEntry, error)
	ListSkillAudit(context.Context, string) ([]domain.SkillCatalogAuditEvent, error)
	CreateSkillRelease(context.Context, domain.SkillRelease, domain.SkillReleaseActor) (domain.SkillRelease, bool, error)
	ListSkillReleases(context.Context) ([]domain.SkillRelease, error)
	CurrentSkillRelease(context.Context) (domain.SkillRelease, bool, error)
	GetSkillRelease(context.Context, string) (domain.SkillRelease, error)
	// SetSkillReleaseStatus(id, status, reason, actor)
	SetSkillReleaseStatus(context.Context, string, string, string, domain.SkillReleaseActor) (domain.SkillRelease, error)
	SkillReleaseAudit(context.Context, string, int) ([]domain.SkillReleaseAuditEvent, error)
	SkillReleaseFile(context.Context, string, string) (domain.SkillReleaseFile, error)
	RecordSkillReleaseEvent(context.Context, domain.SkillReleaseAuditEvent) error
	ListManagedModels(context.Context) ([]domain.PublicModel, error)
	CreateManagedModel(context.Context, domain.PublicModel) (domain.PublicModel, error)
	UpdateManagedModel(context.Context, string, domain.PublicModel) (domain.PublicModel, error)
	UpdateManagedModelCAS(context.Context, string, int, domain.PublicModel) (domain.PublicModel, error)
	PutModelProviderIcon(context.Context, domain.ModelProviderIcon) error
	ModelProviderIcon(context.Context, string) (domain.ModelProviderIcon, error)
	CreateManagedOrganization(context.Context, domain.Organization) (domain.ManagedOrganization, error)
	ManagedOrganization(context.Context, string) (domain.ManagedOrganization, error)
	UpdateManagedOrganization(context.Context, string, domain.Organization, []string, int) (domain.ManagedOrganization, error)
	GrantAppToOrganization(context.Context, string, string, int) (domain.ManagedOrganization, error)
	RevokeAppFromOrganization(context.Context, string, string, int) (domain.ManagedOrganization, error)

	ListMCPTokens(context.Context, string) ([]domain.MCPToken, error)
	CreateMCPToken(context.Context, domain.MCPToken) (domain.MCPToken, error)
	RevokeMCPToken(context.Context, string, string, string, time.Time) error
	UpdateMCPToken(context.Context, string, string, string, domain.MCPTokenUpdate) (domain.MCPToken, error)
	MCPTokenBySecretHash(context.Context, [32]byte) (domain.MCPToken, error)
	TouchMCPToken(context.Context, string, time.Time) error
	CreateModelCredentialTicket(context.Context, domain.ModelCredentialTicket) error
	ConsumeModelCredentialTicket(context.Context, string, string, string, time.Time) (domain.ModelCredentialTicket, error)
	ModelCredentialTicket(context.Context, string, string, string) (domain.ModelCredentialTicket, error)
	FinishModelCredentialTicket(context.Context, string, string, int, string) error
	SaveModelProbeReceipt(context.Context, domain.ModelProbeReceipt) error
	ModelProbeReceipt(context.Context, string) (domain.ModelProbeReceipt, error)
	BeginModelPublication(context.Context, domain.ModelPublicationStage) (domain.ModelPublicationStage, error)
	ModelPublication(context.Context, string) (domain.ModelPublicationStage, error)
	AdvanceModelPublication(context.Context, string, string, domain.ModelPublicationStage) (domain.ModelPublicationStage, error)
	CreativeResourceStore
}
