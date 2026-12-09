package discussion

type Device struct {
	DeviceID      string `json:"device_id"`
	DeviceName    string `json:"device_name"`
	NickName      string `json:"nick_name"`
	AgentID       uint   `json:"agent_id"`
	AgentName     string `json:"agent_name"`
	AgentNickname string `json:"agent_nickname"`
}

type Participant struct {
	DeviceID    string
	DisplayName string
	Aliases     []string
}

type Intent struct {
	Participants []Participant
	Topic        string
	RawText      string
}

type ParseOptions struct {
	TriggerKeywords []string
	MaxParticipants int
}
