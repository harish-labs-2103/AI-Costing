"""Provider instrumentation.

Two providers ship in this version: OpenAI (including Azure OpenAI, which uses
the same client) and Anthropic. Bedrock, LangChain, LangGraph, CrewAI and MCP
context propagation follow; they are not stubbed here, because an empty module
that imports cleanly and instruments nothing is worse than an absent one.
"""

from ._registry import ADAPTERS, install, installed, uninstall

__all__ = ["install", "uninstall", "installed", "ADAPTERS"]
