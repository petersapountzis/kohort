"""A stateless A2A agent that counts words and Unicode code points."""

import os

from a2a import types
from a2a.helpers import new_text_message
from a2a.server.agent_execution import AgentExecutor, RequestContext
from a2a.server.events import EventQueue
from a2a.server.request_handlers import DefaultRequestHandler
from a2a.server.routes import create_agent_card_routes, create_jsonrpc_routes
from a2a.server.tasks import InMemoryTaskStore
from a2a.utils.errors import TaskNotCancelableError
from starlette.applications import Starlette


class TextStats(AgentExecutor):
    async def execute(self, context: RequestContext, event_queue: EventQueue) -> None:
        text = context.get_user_input()
        reply = f"Words: {len(text.split())}. Characters: {len(text)}."
        await event_queue.enqueue_event(new_text_message(reply, context_id=context.context_id))

    async def cancel(self, context: RequestContext, event_queue: EventQueue) -> None:
        raise TaskNotCancelableError()


card = types.AgentCard(
    name="Text statistics",
    description="Count whitespace-separated words and Unicode code points in a message.",
    version="1.0.0",
    supported_interfaces=[
        types.AgentInterface(
            url=os.getenv("A2A_URL", "http://127.0.0.1:8080/"),
            protocol_binding="JSONRPC",
            protocol_version="1.0",
        )
    ],
    capabilities=types.AgentCapabilities(),
    default_input_modes=["text/plain"],
    default_output_modes=["text/plain"],
    skills=[
        types.AgentSkill(
            id="text-stats",
            name="Count words and characters",
            description="Returns word and character counts, including spaces in the character count.",
            tags=["text", "count"],
            examples=["hello kohort"],
        )
    ],
)
handler = DefaultRequestHandler(
    agent_executor=TextStats(),
    agent_card=card,
    task_store=InMemoryTaskStore(),
    validate_input_modes=True,
)
app = Starlette(routes=[
    *create_agent_card_routes(card),
    *create_jsonrpc_routes(handler, rpc_url="/"),
])
