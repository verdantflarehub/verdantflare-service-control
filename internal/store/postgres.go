package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

// Postgres persists the initial modular-monolith repository as one JSONB aggregate.
// Mutations lock the single aggregate row, so this implementation is safe across
// multiple processes but intentionally optimized for the first production release.
type Postgres struct {
	db *sql.DB
}

type persistedState struct {
	IdentityRevision   uint64                                    `json:"assistantIdentityRevision,string,omitempty"`
	HandoffEpoch       uint64                                    `json:"handoffEpoch,string,omitempty"`
	HandoffIntents     map[string]HandoffIntent                  `json:"handoffIntents,omitempty"`
	Users              map[string]domain.CenterUser              `json:"users"`
	Organizations      map[string]domain.Organization            `json:"organizations"`
	Apps               map[string]domain.App                     `json:"apps"`
	AppVersions        map[string]map[string]domain.AppVersion   `json:"appVersions"`
	StudioPolicies     map[string]domain.StudioCapabilityPolicy  `json:"studioPolicies,omitempty"`
	StudioPolicyAudit  []domain.StudioCapabilityPolicyAuditEvent `json:"studioPolicyAudit,omitempty"`
	StationGrants      map[string]domain.StationTestGrant        `json:"stationGrants"`
	Entitlements       map[string]map[string]bool                `json:"entitlements"`
	Sessions           map[string]domain.ExperienceSession       `json:"sessions"`
	ModelRuns          map[string]domain.ModelExperienceRun      `json:"modelRuns"`
	APIKeys            map[string]persistedAPIKey                `json:"apiKeys"`
	MCPTokens          map[string]persistedMCPToken              `json:"mcpTokens,omitempty"`
	CredentialTickets  map[string]domain.ModelCredentialTicket   `json:"credentialTickets,omitempty"`
	ModelProbeReceipts map[string]domain.ModelProbeReceipt       `json:"modelProbeReceipts,omitempty"`
	ModelPublications  map[string]domain.ModelPublicationStage   `json:"modelPublications,omitempty"`
	Models             []domain.Model                            `json:"models"`
	PublicModels       map[string]domain.PublicModel             `json:"publicModels"`
	ModelIcons         map[string]domain.ModelProviderIcon       `json:"modelIcons,omitempty"`
	Tasks              []domain.APITask                          `json:"tasks"`
	Members            map[string][]domain.Member                `json:"members"`
	Billing            map[string]domain.BillingSummary          `json:"billing"`
	Releases           []domain.Release                          `json:"releases"`
	OpsOrgs            []domain.OperationsOrganization           `json:"operationsOrganizations"`
}

// Keep the verifier in private repository state while domain.APIKey continues
// to omit it from every HTTP JSON response.
type persistedAPIKey struct {
	domain.APIKey
	SecretHash [32]byte `json:"secretHash"`
}

type persistedMCPToken struct {
	domain.MCPToken
	SealedSecret string   `json:"sealedSecret,omitempty"`
	LoginSubject string   `json:"loginSubject"`
	SecretHash   [32]byte `json:"secretHash"`
}

func OpenPostgres(databaseURL string, maxOpen, maxIdle int, _ time.Time) (*Postgres, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	seed, err := encodeMemory(NewMemoryBootstrap())
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO control_repository_state (singleton, state, updated_at)
		VALUES (TRUE, $1, NOW())
		ON CONFLICT (singleton) DO NOTHING`, seed); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize control repository: %w", err)
	}
	if err := seedPostgresSkillCatalog(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize skill catalog: %w", err)
	}
	if err := ensureCreativeResourceSchema(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize creative resources: %w", err)
	}
	if err := ensureSkillReleaseSchema(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize skill releases: %w", err)
	}
	return &Postgres{db: db}, nil
}

func (p *Postgres) Close() error { return p.db.Close() }

// Keep the old snapshot readable by old replicas. Only current replicas read
// the organization-bound tokens alongside it, under the same row lock.
const selectMCPState = `SELECT jsonb_set(state, '{mcpTokens}',
	COALESCE(state->'mcpTokens', '{}'::jsonb) || scoped_mcp_tokens)
	FROM control_repository_state WHERE singleton=TRUE`

func (p *Postgres) read(ctx context.Context) (*Memory, error) {
	var raw []byte
	if err := p.db.QueryRowContext(ctx, selectMCPState).Scan(&raw); err != nil {
		return nil, fmt.Errorf("read control repository: %w", err)
	}
	return decodeMemory(raw)
}

func (p *Postgres) mutate(ctx context.Context, operation func(*Memory) error) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin control repository transaction: %w", err)
	}
	defer tx.Rollback()
	if err := mutateControlState(ctx, tx, operation); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit control repository: %w", err)
	}
	return nil
}

func mutateControlState(ctx context.Context, tx *sql.Tx, operation func(*Memory) error) error {
	var raw []byte
	if err := tx.QueryRowContext(ctx, selectMCPState+" FOR UPDATE").Scan(&raw); err != nil {
		return fmt.Errorf("lock control repository: %w", err)
	}
	memory, err := decodeMemory(raw)
	if err != nil {
		return err
	}
	beforeIdentity, err := authorizationFingerprint(memory)
	if err != nil {
		return err
	}
	if err := operation(memory); err != nil {
		return err
	}
	afterIdentity, err := authorizationFingerprint(memory)
	if err != nil {
		return err
	}
	if beforeIdentity != afterIdentity && memory.identityRevision != 0 {
		if memory.identityRevision == math.MaxUint64 {
			return identityUnavailable()
		}
		memory.identityRevision++
	}
	scoped := make(map[string]persistedMCPToken)
	updated, err := encodeSnapshot(memory, scoped)
	if err != nil {
		return err
	}
	encodedTokens, err := json.Marshal(scoped)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE control_repository_state SET state=$1,scoped_mcp_tokens=$2,updated_at=NOW() WHERE singleton=TRUE`, updated, encodedTokens); err != nil {
		return fmt.Errorf("persist control repository: %w", err)
	}
	return nil
}

func encodeMemory(m *Memory) ([]byte, error) {
	return encodeSnapshot(m, nil)
}

func encodeSnapshot(m *Memory, scoped map[string]persistedMCPToken) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	keys := make(map[string]persistedAPIKey, len(m.apiKeys))
	for id, key := range m.apiKeys {
		keys[id] = persistedAPIKey{APIKey: key, SecretHash: key.SecretHash}
	}
	tokens := make(map[string]persistedMCPToken, len(m.mcpTokens))
	for id, token := range m.mcpTokens {
		record := persistedMCPToken{MCPToken: token, LoginSubject: token.LoginSubject, SecretHash: token.SecretHash, SealedSecret: token.SealedSecret}
		if scoped != nil && (token.OrganizationID != "" || token.Revision > 1 || token.SealedSecret != "") {
			scoped[id] = record
		} else {
			tokens[id] = record
		}
	}
	raw, err := json.Marshal(persistedState{
		IdentityRevision: m.identityRevision,
		HandoffEpoch:     m.handoffEpoch, HandoffIntents: m.handoffIntents,
		Users: m.users, Organizations: m.organizations, Apps: m.apps, AppVersions: m.appVersions, StudioPolicies: m.studioPolicies, StudioPolicyAudit: m.studioPolicyAudit, StationGrants: m.stationGrants, Entitlements: m.entitlements,
		Sessions: m.sessions, ModelRuns: m.modelRuns, APIKeys: keys, MCPTokens: tokens, Models: m.models, PublicModels: m.publicModels, ModelIcons: m.modelIcons, Tasks: m.tasks,
		CredentialTickets:  m.credentialTickets,
		ModelProbeReceipts: m.modelProbeReceipts,
		ModelPublications:  m.modelPublications,
		Members:            m.members, Billing: m.billing, Releases: m.releases, OpsOrgs: m.opsOrgs,
	})
	if err != nil {
		return nil, fmt.Errorf("encode control repository: %w", err)
	}
	return raw, nil
}

func decodeMemory(raw []byte) (*Memory, error) {
	var state persistedState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("decode control repository: %w", err)
	}
	keys := make(map[string]domain.APIKey, len(state.APIKeys))
	for id, persisted := range state.APIKeys {
		key := persisted.APIKey
		key.SecretHash = persisted.SecretHash
		if key.SecretHash == ([32]byte{}) && key.Status == "有效" {
			key.Status = "需重建"
		}
		keys[id] = key
	}
	tokens := make(map[string]domain.MCPToken, len(state.MCPTokens))
	for id, persisted := range state.MCPTokens {
		token := persisted.MCPToken
		token.SealedSecret = persisted.SealedSecret
		token.LoginSubject, token.SecretHash = persisted.LoginSubject, persisted.SecretHash
		tokens[id] = normalizeMCPToken(token)
	}
	return &Memory{
		identityRevision: state.IdentityRevision,
		handoffEpoch:     state.HandoffEpoch, handoffIntents: state.HandoffIntents,
		users: state.Users, organizations: state.Organizations, apps: state.Apps, appVersions: state.AppVersions, studioPolicies: state.StudioPolicies, studioPolicyAudit: state.StudioPolicyAudit, stationGrants: state.StationGrants,
		entitlements: state.Entitlements, sessions: state.Sessions, modelRuns: state.ModelRuns, apiKeys: keys, mcpTokens: tokens,
		credentialTickets:  state.CredentialTickets,
		modelProbeReceipts: state.ModelProbeReceipts,
		modelPublications:  state.ModelPublications,
		models:             state.Models, publicModels: state.PublicModels, modelIcons: state.ModelIcons, tasks: state.Tasks, members: state.Members, billing: state.Billing,
		releases: state.Releases, opsOrgs: state.OpsOrgs,
	}, nil
}

func (p *Postgres) CenterContext(ctx context.Context, subject string) (domain.CenterContext, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.CenterContext{}, err
	}
	return m.CenterContext(ctx, subject)
}
func (p *Postgres) SetActiveOrganization(ctx context.Context, subject, organizationID string) (result domain.CenterContext, err error) {
	err = p.mutate(ctx, func(m *Memory) error {
		var e error
		result, e = m.SetActiveOrganization(ctx, subject, organizationID)
		return e
	})
	return
}
func (p *Postgres) ActiveOrganization(ctx context.Context, subject string) (domain.Organization, []string, string, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.Organization{}, nil, "", err
	}
	return m.ActiveOrganization(ctx, subject)
}
func (p *Postgres) Organization(ctx context.Context, id string) (domain.Organization, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.Organization{}, err
	}
	return m.Organization(ctx, id)
}
func (p *Postgres) UpdateOrganization(ctx context.Context, id string, update domain.Organization) (result domain.Organization, err error) {
	err = p.mutate(ctx, func(m *Memory) error { var e error; result, e = m.UpdateOrganization(ctx, id, update); return e })
	return
}
func (p *Postgres) ListApps(ctx context.Context, organizationID string) ([]domain.App, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListApps(ctx, organizationID)
}
func (p *Postgres) GetApp(ctx context.Context, organizationID, appID string) (domain.App, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.App{}, err
	}
	return m.GetApp(ctx, organizationID, appID)
}
func (p *Postgres) ListExperienceSessions(ctx context.Context, organizationID string) ([]domain.ExperienceSession, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListExperienceSessions(ctx, organizationID)
}
func (p *Postgres) CreateExperienceSession(ctx context.Context, organizationID, centerUserID string, app domain.App, region string, duration time.Duration, reservedCredits int) (result domain.ExperienceSession, err error) {
	err = p.mutate(ctx, func(m *Memory) error {
		var e error
		result, e = m.CreateExperienceSession(ctx, organizationID, centerUserID, app, region, duration, reservedCredits)
		return e
	})
	return
}
func (p *Postgres) CloseExperienceSession(ctx context.Context, organizationID, sessionID string) (result domain.ExperienceSession, err error) {
	err = p.mutate(ctx, func(m *Memory) error {
		var e error
		result, e = m.CloseExperienceSession(ctx, organizationID, sessionID)
		return e
	})
	return
}
func (p *Postgres) ListAPIKeys(ctx context.Context, organizationID string) ([]domain.APIKey, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListAPIKeys(ctx, organizationID)
}
func (p *Postgres) CreateAPIKey(ctx context.Context, organizationID string, key domain.APIKey) (result domain.APIKey, err error) {
	err = p.mutate(ctx, func(m *Memory) error { var e error; result, e = m.CreateAPIKey(ctx, organizationID, key); return e })
	return
}
func (p *Postgres) RevokeAPIKey(ctx context.Context, organizationID, keyID string) error {
	return p.mutate(ctx, func(m *Memory) error { return m.RevokeAPIKey(ctx, organizationID, keyID) })
}
func (p *Postgres) ListModels(ctx context.Context, organizationID string) ([]domain.Model, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListModels(ctx, organizationID)
}
func (p *Postgres) ListAPITasks(ctx context.Context, organizationID string) ([]domain.APITask, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListAPITasks(ctx, organizationID)
}
func (p *Postgres) Usage(ctx context.Context, organizationID string) (domain.UsageSummary, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.UsageSummary{}, err
	}
	return m.Usage(ctx, organizationID)
}
func (p *Postgres) ListMembers(ctx context.Context, organizationID string) ([]domain.Member, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListMembers(ctx, organizationID)
}
func (p *Postgres) BoundLoginSubjects(ctx context.Context) (map[string]bool, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.BoundLoginSubjects(ctx)
}
func (p *Postgres) BindLoginUser(ctx context.Context, organizationID, subject, email, role string) (result domain.Member, err error) {
	err = p.mutate(ctx, func(m *Memory) error {
		var e error
		result, e = m.BindLoginUser(ctx, organizationID, subject, email, role)
		return e
	})
	return
}
func (p *Postgres) TransferLoginUser(ctx context.Context, sourceID, targetID, memberID, role, actorSubject string) (result domain.Member, err error) {
	err = p.mutate(ctx, func(m *Memory) error {
		var e error
		result, e = m.TransferLoginUser(ctx, sourceID, targetID, memberID, role, actorSubject)
		return e
	})
	return
}
func (p *Postgres) AddMember(ctx context.Context, organizationID string, member domain.Member) (result domain.Member, err error) {
	err = p.mutate(ctx, func(m *Memory) error { var e error; result, e = m.AddMember(ctx, organizationID, member); return e })
	return
}
func (p *Postgres) UpdateMember(ctx context.Context, organizationID, memberID, role, status, actorSubject string) (result domain.Member, err error) {
	err = p.mutate(ctx, func(m *Memory) error {
		var e error
		result, e = m.UpdateMember(ctx, organizationID, memberID, role, status, actorSubject)
		return e
	})
	return
}
func (p *Postgres) Billing(ctx context.Context, organizationID string) (domain.BillingSummary, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.BillingSummary{}, err
	}
	return m.Billing(ctx, organizationID)
}
func (p *Postgres) ListReleases(ctx context.Context) ([]domain.Release, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListReleases(ctx)
}
func (p *Postgres) ListOperationsOrganizations(ctx context.Context) ([]domain.OperationsOrganization, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListOperationsOrganizations(ctx)
}

func (p *Postgres) ListMCPTokens(ctx context.Context, subject string) ([]domain.MCPToken, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListMCPTokens(ctx, subject)
}
func (p *Postgres) CreateMCPToken(ctx context.Context, token domain.MCPToken) (result domain.MCPToken, err error) {
	err = p.mutate(ctx, func(m *Memory) error { var e error; result, e = m.CreateMCPToken(ctx, token); return e })
	return
}
func (p *Postgres) RevokeMCPToken(ctx context.Context, subject, orgID, tokenID string, at time.Time) error {
	return p.mutate(ctx, func(m *Memory) error { return m.RevokeMCPToken(ctx, subject, orgID, tokenID, at) })
}
func (p *Postgres) UpdateMCPToken(ctx context.Context, subject, orgID, id string, update domain.MCPTokenUpdate) (domain.MCPToken, error) {
	var result domain.MCPToken
	err := p.mutate(ctx, func(m *Memory) error {
		updated, err := m.UpdateMCPToken(ctx, subject, orgID, id, update)
		result = updated
		return err
	})
	return result, err
}
func (p *Postgres) MCPTokenBySecretHash(ctx context.Context, hash [32]byte) (domain.MCPToken, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.MCPToken{}, err
	}
	return m.MCPTokenBySecretHash(ctx, hash)
}
func (p *Postgres) TouchMCPToken(ctx context.Context, tokenID string, at time.Time) error {
	return p.mutate(ctx, func(m *Memory) error { return m.TouchMCPToken(ctx, tokenID, at) })
}

func (p *Postgres) CreateModelCredentialTicket(ctx context.Context, ticket domain.ModelCredentialTicket) error {
	return p.mutate(ctx, func(m *Memory) error { return m.CreateModelCredentialTicket(ctx, ticket) })
}

func (p *Postgres) ConsumeModelCredentialTicket(ctx context.Context, digest, tokenID, subject string, at time.Time) (result domain.ModelCredentialTicket, err error) {
	err = p.mutate(ctx, func(m *Memory) error {
		var operationErr error
		result, operationErr = m.ConsumeModelCredentialTicket(ctx, digest, tokenID, subject, at)
		return operationErr
	})
	return
}

func (p *Postgres) ModelCredentialTicket(ctx context.Context, digest, tokenID, subject string) (domain.ModelCredentialTicket, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.ModelCredentialTicket{}, err
	}
	return m.ModelCredentialTicket(ctx, digest, tokenID, subject)
}

func (p *Postgres) FinishModelCredentialTicket(ctx context.Context, digest, status string, channelID int, gatewayRevision string) error {
	return p.mutate(ctx, func(m *Memory) error {
		return m.FinishModelCredentialTicket(ctx, digest, status, channelID, gatewayRevision)
	})
}

func (p *Postgres) SaveModelProbeReceipt(ctx context.Context, receipt domain.ModelProbeReceipt) error {
	return p.mutate(ctx, func(m *Memory) error { return m.SaveModelProbeReceipt(ctx, receipt) })
}

func (p *Postgres) ModelProbeReceipt(ctx context.Context, modelID string) (domain.ModelProbeReceipt, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.ModelProbeReceipt{}, err
	}
	return m.ModelProbeReceipt(ctx, modelID)
}

func (p *Postgres) BeginModelPublication(ctx context.Context, stage domain.ModelPublicationStage) (result domain.ModelPublicationStage, err error) {
	err = p.mutate(ctx, func(m *Memory) error { var e error; result, e = m.BeginModelPublication(ctx, stage); return e })
	return
}

func (p *Postgres) ModelPublication(ctx context.Context, modelID string) (domain.ModelPublicationStage, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.ModelPublicationStage{}, err
	}
	return m.ModelPublication(ctx, modelID)
}

func (p *Postgres) AdvanceModelPublication(ctx context.Context, modelID, expected string, stage domain.ModelPublicationStage) (result domain.ModelPublicationStage, err error) {
	err = p.mutate(ctx, func(m *Memory) error {
		var e error
		result, e = m.AdvanceModelPublication(ctx, modelID, expected, stage)
		return e
	})
	return
}
