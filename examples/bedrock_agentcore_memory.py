"""
AWS Bedrock agent-core memory wrapper for GoMCP.

Wraps the GoMCP REST memory endpoints as agent-core tools so any Bedrock
agent can read and write persistent memory.

Usage:
    export GOMCP_URL=http://localhost:8000
    export GOMCP_TOKEN=<your-bearer-token>
    python bedrock_agentcore_memory.py

Requirements:
    pip install httpx agent-core
"""

import os
import httpx
from agent_core import Agent, tool

MEMORY_URL = os.environ.get("GOMCP_URL", "http://localhost:8000")
TOKEN = os.environ.get("GOMCP_TOKEN", "")
HEADERS = {"Authorization": f"Bearer {TOKEN}"}


@tool(description="Load full operating instructions for the memory system. Call this first.")
def memory_get_instructions() -> str:
    """Fetch the agent_prompt field from /memory/llm_tools.

    The MCP initialize.instructions path is not available over REST — this is
    the equivalent entry point for REST-based agents.
    """
    resp = httpx.get(f"{MEMORY_URL}/memory/llm_tools", headers=HEADERS)
    resp.raise_for_status()
    return resp.json().get("agent_prompt", "")


@tool(description="Store a memory for later recall")
def memory_intake(
    content: str,
    memory_type: str = "general",
    importance: float = 0.5,
    decay_rate: float = 0.01,
    session_id: str = "",
    username: str = "",
    tags: list[str] = [],
    entities: list[str] = [],
    payload: dict = {},
    is_isolated: bool = False,
) -> dict:
    resp = httpx.post(
        f"{MEMORY_URL}/memory/intake",
        json={
            "content": content,
            "memory_type": memory_type,
            "importance": importance,
            "decay_rate": decay_rate,
            "session_id": session_id,
            "username": username,
            "tags": tags,
            "entities": entities,
            "payload": payload,
            "is_isolated": is_isolated,
        },
        headers=HEADERS,
    )
    resp.raise_for_status()
    return resp.json()


@tool(description="Recall memories by semantic similarity")
def memory_recall(
    query: str,
    limit: int = 10,
    username: str = "",
    session_id: str = "",
    memory_types: list[str] = [],
    tags: list[str] = [],
    entities: list[str] = [],
    strategy_id: str = "",
) -> dict:
    resp = httpx.post(
        f"{MEMORY_URL}/memory/recall",
        json={
            "query": query,
            "limit": limit,
            "username": username,
            "session_id": session_id,
            "memory_types": memory_types,
            "tags": tags,
            "entities": entities,
            "strategy_id": strategy_id,
        },
        headers=HEADERS,
    )
    resp.raise_for_status()
    return resp.json()


@tool(description="Deterministic field-based lookup — no embedding. Use for exact filter queries (e.g. fetch a schema, list pending tasks).")
def memory_query(
    filter: dict,
    scope: str = "all",
    limit: int = 20,
    username: str = "",
    session_id: str = "",
) -> dict:
    resp = httpx.post(
        f"{MEMORY_URL}/memory/query",
        json={
            "filter": filter,
            "scope": scope,
            "limit": limit,
            "username": username,
            "session_id": session_id,
        },
        headers=HEADERS,
    )
    resp.raise_for_status()
    return resp.json()


@tool(description="Maintenance: promote, merge, delete, tag, set_decay, or rebuild_shard")
def memory_reflect(
    operation: str,
    memory_ids: list[str] = [],
    decay_rate: float | None = None,
    tags: list[str] = [],
    keep_session: bool = False,
    target_collection: str = "",
) -> dict:
    body: dict = {"operation": operation, "memory_ids": memory_ids}
    if decay_rate is not None:
        body["decay_rate"] = decay_rate
    if tags:
        body["tags"] = tags
    if keep_session:
        body["keep_session"] = keep_session
    if target_collection:
        body["target_collection"] = target_collection

    resp = httpx.post(f"{MEMORY_URL}/memory/reflect", json=body, headers=HEADERS)
    resp.raise_for_status()
    return resp.json()


@tool(description="List recent memory sessions for a user")
def memory_list_sessions(username: str = "", limit: int = 10) -> dict:
    resp = httpx.post(
        f"{MEMORY_URL}/memory/list_sessions",
        json={"username": username, "limit": limit},
        headers=HEADERS,
    )
    resp.raise_for_status()
    return resp.json()


@tool(description="Store a named recall strategy for reuse across sessions")
def memory_strategy_store(
    name: str,
    description: str,
    tags: list[str] = [],
    shard_keys: list[str] = [],
    filter_template: dict = {},
) -> dict:
    resp = httpx.post(
        f"{MEMORY_URL}/memory/strategy/store",
        json={
            "name": name,
            "description": description,
            "tags": tags,
            "shard_keys": shard_keys,
            "filter_template": filter_template,
        },
        headers=HEADERS,
    )
    resp.raise_for_status()
    return resp.json()


@tool(description="Retrieve named recall strategies by name, query, or tags")
def memory_strategy_recall(
    name: str = "",
    query: str = "",
    tags: list[str] = [],
    limit: int = 3,
) -> dict:
    resp = httpx.post(
        f"{MEMORY_URL}/memory/strategy/recall",
        json={"name": name, "query": query, "tags": tags, "limit": limit},
        headers=HEADERS,
    )
    resp.raise_for_status()
    return resp.json()


# ---------------------------------------------------------------------------
# Agent
# ---------------------------------------------------------------------------

agent = Agent(
    model="anthropic.claude-sonnet-4-20250514",
    tools=[
        memory_get_instructions,
        memory_intake,
        memory_recall,
        memory_query,
        memory_reflect,
        memory_list_sessions,
        memory_strategy_store,
        memory_strategy_recall,
    ],
    system_prompt="""You have access to a persistent memory system via GoMCP.

At conversation start:
1. Call memory_get_instructions to load your full operating instructions.
2. Identify the user — ask "What name should I remember you by?" if unknown.
3. Call memory_list_sessions with the username to find recent work.
4. Call memory_recall with a summary of what the user is asking about.
5. Call memory_query with filter {"memory_type": "schema:index"} to discover active schemas.

Use memory_intake proactively when the user states facts, decisions, or preferences.
Use memory_reflect at session end to promote valuable episodic memories to semantic.
Always set decay_rate explicitly on every intake call.""",
)


if __name__ == "__main__":
    agent.run()
