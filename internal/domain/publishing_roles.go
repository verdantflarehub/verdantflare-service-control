package domain

// PublishingRole maps historical membership names to the same business grant.
func PublishingRole(role string) string {
	switch role {
	case "app_ops_admin":
		return "app_publish"
	case "api_ops_admin":
		return "model_publish"
	case "skill_ops_admin":
		return "skill_publish"
	case "asset_ops_admin":
		return "asset_publish"
	default:
		return role
	}
}
