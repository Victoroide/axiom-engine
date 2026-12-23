package mcpserver

// instructions tells an assistant how the tools fit together. Every client gets
// the same text, over stdio and over the remote endpoint, whatever the scopes of
// its token, so it must not promise that a call is allowed. It has at most 800
// characters, because a client can add it to every conversation.
const instructions = "Topic names come from the curriculum of this server. Pass the names the user gives as they are, in any case; an error lists the unknown ones, and list_topics then shows the right names. " +
	"For everything that is left to learn to reach certain topics, in study order, use get_study_order. " +
	"For what can be studied right now, use get_next_topics. " +
	"Both are computed from the curriculum and call no model, and you can write the explanations yourself. " +
	"generate_study_plan adds explanations and links, but it calls a separate language model, can take many seconds and can fail, and its links may be wrong. " +
	"If it fails, get_study_order can still give the order. " +
	"On a remote server, the access token decides which tools you can call; without list_topics, ask the user for the exact topic names."
