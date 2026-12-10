package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func memberRole(roles []string) string {
	for _, candidate := range []struct{ key, label string }{
		{"organization_admin", "组织管理员"}, {"billing_viewer", "财务查看者"},
		{"developer", "开发者"}, {"member", "成员"},
	} {
		for _, role := range roles {
			if role == candidate.key {
				return candidate.label
			}
		}
	}
	return "成员"
}

func memberRoleKey(label string) string {
	switch label {
	case "组织管理员":
		return "organization_admin"
	case "财务查看者":
		return "billing_viewer"
	case "开发者":
		return "developer"
	default:
		return "member"
	}
}

func (m *Memory) BoundLoginSubjects(_ context.Context) (map[string]bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make(map[string]bool, len(m.users))
	for subject := range m.users {
		result[subject] = true
	}
	return result, nil
}

func (m *Memory) BindLoginUser(_ context.Context, organizationID, subject, email, role string) (domain.Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	organization, exists := m.organizations[organizationID]
	if !exists {
		return domain.Member{}, domain.NewError(404, "organization_not_found", "组织不存在")
	}
	if organization.Status == "冻结" {
		return domain.Member{}, domain.NewError(409, "organization_frozen", "组织已冻结")
	}
	if existing, exists := m.users[subject]; exists {
		membership, ok := membershipFor(existing, organizationID)
		if !ok || memberRole(membership.Roles) != role || membership.Status == "停用" || !strings.EqualFold(existing.Email, email) {
			return domain.Member{}, domain.NewError(409, "user_already_bound", "用户已有组织关系，请在成员管理中调整")
		}
		for _, member := range m.membersForLocked(organizationID) {
			if member.ID == subject {
				return member, nil
			}
		}
	}
	for id, user := range m.users {
		if id != subject && strings.EqualFold(user.Email, email) {
			return domain.Member{}, domain.NewError(409, "email_already_bound", "邮箱已绑定其他 Login 用户")
		}
	}
	random := make([]byte, 12)
	if _, err := rand.Read(random); err != nil {
		return domain.Member{}, err
	}
	local := strings.Split(email, "@")[0]
	m.users[subject] = domain.CenterUser{CenterUserID: "cu_" + hex.EncodeToString(random), LoginSubject: subject, DisplayName: local,
		Email: email, ActiveOrganizationID: organizationID,
		Memberships: []domain.Membership{{OrganizationID: organizationID, Roles: []string{memberRoleKey(role)}, Status: "正常"}}}
	remaining := m.members[organizationID][:0]
	for _, member := range m.members[organizationID] {
		if !strings.EqualFold(member.Email, email) {
			remaining = append(remaining, member)
		}
	}
	m.members[organizationID] = remaining
	for _, member := range m.membersForLocked(organizationID) {
		if member.ID == subject {
			return member, nil
		}
	}
	return domain.Member{}, domain.NewError(500, "member_bind_failed", "成员绑定失败")
}

func (m *Memory) TransferLoginUser(_ context.Context, sourceID, targetID, memberID, role, actorSubject string) (domain.Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sourceID == targetID {
		return domain.Member{}, domain.NewError(400, "member_transfer_same_organization", "请选择不同的目标组织")
	}
	if memberID == actorSubject {
		return domain.Member{}, domain.NewError(409, "self_change_forbidden", "不能调整自己的组织")
	}
	if _, exists := m.organizations[sourceID]; !exists {
		return domain.Member{}, domain.NewError(404, "organization_not_found", "来源组织不存在")
	}
	target, exists := m.organizations[targetID]
	if !exists {
		return domain.Member{}, domain.NewError(404, "organization_not_found", "目标组织不存在")
	}
	if target.Status == "冻结" {
		return domain.Member{}, domain.NewError(409, "organization_frozen", "目标组织已冻结")
	}
	user, exists := m.users[memberID]
	if !exists {
		return domain.Member{}, domain.NewError(404, "member_not_found", "已绑定成员不存在")
	}
	source, hasSource := membershipFor(user, sourceID)
	if !hasSource {
		return domain.Member{}, domain.NewError(409, "member_transfer_conflict", "成员已不属于来源组织，请刷新后重试")
	}
	if _, hasTarget := membershipFor(user, targetID); hasTarget {
		return domain.Member{}, domain.NewError(409, "member_transfer_conflict", "成员已属于目标组织")
	}
	for _, role := range source.Roles {
		if role == "customer_success_admin" || role == "app_ops_admin" || role == "api_ops_admin" || role == "skill_ops_admin" || role == "asset_ops_admin" {
			return domain.Member{}, domain.NewError(409, "protected_member_transfer", "内部运营账号不能通过成员转移变更")
		}
	}
	if source.Status != "" && source.Status != "正常" && source.Status != "停用" {
		return domain.Member{}, domain.NewError(409, "member_transfer_conflict", "成员状态不支持转移")
	}
	if source.Status != "停用" && memberRole(source.Roles) == "组织管理员" && m.activeAdminCountLocked(sourceID) <= 1 {
		return domain.Member{}, domain.NewError(409, "last_admin_forbidden", "不能转移最后一位组织管理员")
	}
	remaining := make([]domain.Membership, 0, len(user.Memberships))
	for _, membership := range user.Memberships {
		if membership.OrganizationID != sourceID {
			remaining = append(remaining, membership)
		}
	}
	status := source.Status
	if status == "" {
		status = "正常"
	}
	user.Memberships = append(remaining, domain.Membership{OrganizationID: targetID, Roles: []string{memberRoleKey(role)}, Status: status})
	if user.ActiveOrganizationID == sourceID {
		user.ActiveOrganizationID = targetID
	}
	m.users[memberID] = user
	// A historical unbound invitation for the same email is not a second member.
	pending := m.members[targetID][:0]
	for _, member := range m.members[targetID] {
		if !strings.EqualFold(member.Email, user.Email) {
			pending = append(pending, member)
		}
	}
	m.members[targetID] = pending
	for _, member := range m.membersForLocked(targetID) {
		if member.ID == memberID {
			return member, nil
		}
	}
	return domain.Member{}, domain.NewError(500, "member_transfer_failed", "成员组织调整失败")
}

// Bound members may predate the status field. Show that a check is needed
// before a privileged grant without changing the stored membership.
func boundMemberStatus(status string) (string, error) {
	switch status {
	case "正常":
		return status, nil
	case "停用":
		return status, domain.NewError(409, "membership_disabled", "成员已停用")
	case "":
		return "待核验", domain.NewError(409, "membership_status_missing", "成员缺少状态，请核验并补齐成员记录")
	default:
		return "状态未知", domain.NewError(409, "membership_status_unknown", "无法识别成员状态，请核验成员记录")
	}
}

func (m *Memory) membersForLocked(organizationID string) []domain.Member {
	result := make([]domain.Member, 0, len(m.members[organizationID])+len(m.users))
	boundEmails := map[string]bool{}
	for subject, user := range m.users {
		membership, ok := membershipFor(user, organizationID)
		if !ok {
			continue
		}
		status, _ := boundMemberStatus(membership.Status)
		name := user.DisplayName
		if name == "" {
			name = strings.Split(user.Email, "@")[0]
		}
		avatar := "?"
		if name != "" {
			avatar = strings.ToUpper(string([]rune(name)[0]))
		}
		result = append(result, domain.Member{ID: subject, CenterUserID: user.CenterUserID, Name: name, Email: user.Email, Role: memberRole(membership.Roles), Joined: "已绑定 Login", Status: status, Avatar: avatar})
		boundEmails[strings.ToLower(user.Email)] = true
	}
	for _, member := range m.members[organizationID] {
		if boundEmails[strings.ToLower(member.Email)] {
			continue
		}
		if member.ID == "" {
			member.ID = "legacy:" + strings.ToLower(member.Email)
		}
		if member.Status == "正常" {
			member.Status = "未绑定"
		}
		result = append(result, member)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Email < result[j].Email })
	return result
}

func (m *Memory) UpdateMember(_ context.Context, organizationID, memberID, role, status, actorSubject string) (domain.Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.organizations[organizationID]; !ok {
		return domain.Member{}, domain.NewError(404, "organization_not_found", "组织不存在")
	}
	if user, ok := m.users[memberID]; ok {
		if memberID == actorSubject {
			return domain.Member{}, domain.NewError(409, "self_change_forbidden", "不能修改自己的角色或状态")
		}
		found := false
		for i, membership := range user.Memberships {
			if membership.OrganizationID != organizationID {
				continue
			}
			found = true
			if status != "正常" && status != "停用" {
				return domain.Member{}, domain.NewError(400, "member_status_invalid", "已绑定用户只能设为正常或停用")
			}
			wasAdmin := memberRole(membership.Roles) == "组织管理员" && membership.Status != "停用"
			willBeAdmin := role == "组织管理员" && status == "正常"
			if wasAdmin && !willBeAdmin && m.activeAdminCountLocked(organizationID) <= 1 {
				return domain.Member{}, domain.NewError(409, "last_admin_forbidden", "不能停用或降级最后一位组织管理员")
			}
			roles := []string{memberRoleKey(role)}
			for _, existing := range membership.Roles {
				if existing != "organization_admin" && existing != "billing_viewer" && existing != "developer" && existing != "member" {
					roles = append(roles, existing)
				}
			}
			user.Memberships[i].Roles = roles
			user.Memberships[i].Status = status
			break
		}
		if !found {
			return domain.Member{}, domain.NewError(404, "member_not_found", "成员不属于该组织")
		}
		m.users[memberID] = user
	} else {
		found := false
		for i, member := range m.members[organizationID] {
			id := member.ID
			if id == "" {
				id = "legacy:" + strings.ToLower(member.Email)
			}
			if id != memberID {
				continue
			}
			if status != "待邀请" && status != "已取消" && status != "未绑定" {
				return domain.Member{}, domain.NewError(400, "member_status_invalid", "未绑定记录只能待邀请、未绑定或取消")
			}
			member.ID, member.Role, member.Status = id, role, status
			m.members[organizationID][i] = member
			found = true
			break
		}
		if !found {
			return domain.Member{}, domain.NewError(404, "member_not_found", "成员记录不存在")
		}
	}
	for _, member := range m.membersForLocked(organizationID) {
		if member.ID == memberID {
			return member, nil
		}
	}
	return domain.Member{}, domain.NewError(404, "member_not_found", "成员记录不存在")
}

func (m *Memory) activeAdminCountLocked(organizationID string) int {
	count := 0
	for _, user := range m.users {
		membership, ok := membershipFor(user, organizationID)
		if ok && membership.Status != "停用" && memberRole(membership.Roles) == "组织管理员" {
			count++
		}
	}
	return count
}
