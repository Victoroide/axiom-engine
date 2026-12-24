package mcpserver

// instructions tells an assistant how the tools fit together. Every client gets
// the same text, over stdio and over the remote endpoint, whatever the scopes of
// its token, so it must not promise that a call is allowed. It has at most 800
// characters, because a client can add it to every conversation.
const instructions = "Topic names come from the curriculum of this server. Pass the names the user gives as they are, in any case; an error lists the unknown ones, and list_topics then shows the right names. " +
	"get_study_order gives all that is left to learn, in order, and get_next_topics what can be studied now. " +
	"If the user asks which prerequisite of a failed topic is missing, get_topic_to_check names one topic to test at a time. " +
	"These call no model. The operator approved the explanations and links in them: give these whole and no others for that topic, and write missing explanations yourself. " +
	"generate_study_plan lets a separate model write them, can take many seconds, can fail, and may add unchecked links. If it fails, use get_study_order. " +
	"On a remote server, the access token decides which tools you can call."
