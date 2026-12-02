package domain

// AssistantAssetCommand is the private compatibility adapter, never an MCP schema.
type AssistantAssetCommand struct {
	Operation      string
	OrganizationID string
	ResourceID     string
	Resource       CreativeResource
	Item           CreativeResourceItem
	Image          []byte
	Video          []byte
	VideoMIME      string
	ItemID         string
	PostKind       string
}
type AssistantAssetResult struct {
	Resource  CreativeResource
	Item      CreativeResourceItem
	Withdrawn bool
}
