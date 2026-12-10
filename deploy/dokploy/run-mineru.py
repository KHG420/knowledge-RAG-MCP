"""Use the existing host MinerU API with lazy loading and Compose GPU scheduling."""

import threading
from contextlib import asynccontextmanager

import main as mineru
import uvicorn


@asynccontextmanager
async def lifespan(_app):
    worker = threading.Thread(target=mineru._auto_sleep_loop, daemon=True)
    worker.start()
    try:
        yield
    finally:
        if mineru.model_ready:
            mineru.unload_model()


def use_compose_scheduler():
    """The knowledge service releases the other models before sending a PDF."""


if __name__ == "__main__":
    mineru.app.router.lifespan_context = lifespan
    mineru._sleep_other_services = use_compose_scheduler
    uvicorn.run(
        mineru.app,
        host="0.0.0.0",
        port=8000,
        limit_concurrency=8,
        timeout_keep_alive=2,
    )
