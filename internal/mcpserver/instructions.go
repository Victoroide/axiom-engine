package mcpserver

// instructions tells an assistant how the tools fit together. Every client gets
// the same text, over stdio and over the remote endpoint, whatever the scopes of
// its token, so it must not promise that a call is allowed. It has at most 800
// characters, because a client can add it to every conversation.
const instructions = "Topic names come from the curriculum of this server. Pass the names the user gives as they are, in any case; an error lists the unknown ones, and list_topics then shows the right names. " +
	"For everything that is left to learn to reach certain topics, in study order, use get_study_order. " +
	"For what can be studied right now, use get_next_topics. " +
	"Both call no model; you can write the explanations yourself. The operator approved the links in their resources: give these and no others for that topic. " +
	"generate_study_plan writes explanations, but calls a separate model, can take many seconds, can fail, and may add wrong links of its own. " +
	"If it fails, use get_study_order. " +
	"On a remote server, the access token decides which tools you can call; without list_topics, ask the user for the exact topic names."
