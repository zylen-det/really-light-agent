import type {
  InitializeResponse,
  RequestPermissionRequest,
  SessionConfigOption,
  SessionNotification,
  SessionUpdate,
} from "@agentclientprotocol/sdk";

export type V2SessionNotification = {
  sessionId: string;
  update: Record<string, unknown> & { sessionUpdate: string };
};

export function toV2ConfigOptions(options: SessionConfigOption[] | null | undefined) {
  return options?.map((option) => {
    const result = { ...option, configId: option.id } as Record<string, unknown>;
    delete result.id;
    if (option.type === "select") {
      result.options = option.options.map((entry) => {
        if (!("group" in entry)) return entry;
        const group = { ...entry, groupId: entry.group } as Record<string, unknown>;
        delete group.group;
        return group;
      });
    }
    return result;
  }) ?? [];
}

export function toV2InitializeResponse(response: InitializeResponse) {
  const sessionCapabilities = response.agentCapabilities?.sessionCapabilities;
  return {
    protocolVersion: 2,
    info: {
      name: response.agentInfo?.name ?? "opencode",
      title: response.agentInfo?.name ?? "OpenCode",
      version: response.agentInfo?.version ?? "unknown",
    },
    capabilities: {
      session: {
        list: sessionCapabilities?.list,
        resume: sessionCapabilities?.resume,
        close: sessionCapabilities?.close,
        fork: sessionCapabilities?.fork,
      },
    },
    authMethods: response.authMethods ?? [],
  };
}

export function toV2SessionResponse<Response extends { configOptions?: SessionConfigOption[] | null }>(response: Response) {
  return {
    ...response,
    configOptions: toV2ConfigOptions(response.configOptions),
  };
}

/** ACP v1 attaches permission details directly as a tool call; v2 wraps them in a subject. */
export function toV2PermissionRequest(request: RequestPermissionRequest) {
  return {
    sessionId: request.sessionId,
    title: request.toolCall.title ?? "Allow tool operation?",
    subject: {
      type: "tool_call",
      toolCall: request.toolCall,
    },
    options: request.options,
    _meta: request._meta,
  };
}

/** Translate the stable ACP v1 update variants that changed shape in draft ACP v2. */
export function toV2SessionNotification(
  notification: SessionNotification,
  generatedMessageId: (sessionId: string, update: SessionUpdate) => string,
): V2SessionNotification | undefined {
  const update = notification.update;
  if (update.sessionUpdate === "tool_call") {
    return {
      sessionId: notification.sessionId,
      update: { ...update, sessionUpdate: "tool_call_update" },
    };
  }
  if (update.sessionUpdate === "plan") {
    return {
      sessionId: notification.sessionId,
      update: {
        sessionUpdate: "plan_update",
        plan: { type: "items", planId: "opencode-plan", entries: update.entries },
      },
    };
  }
  if (update.sessionUpdate === "config_option_update") {
    return {
      sessionId: notification.sessionId,
      update: {
        ...update,
        configOptions: toV2ConfigOptions(update.configOptions),
      },
    };
  }
  if (
    update.sessionUpdate === "user_message_chunk" ||
    update.sessionUpdate === "agent_message_chunk" ||
    update.sessionUpdate === "agent_thought_chunk"
  ) {
    return {
      sessionId: notification.sessionId,
      update: {
        ...update,
        messageId: update.messageId ?? generatedMessageId(notification.sessionId, update),
      },
    };
  }
  if (update.sessionUpdate === "current_mode_update") return undefined;
  return notification as V2SessionNotification;
}
