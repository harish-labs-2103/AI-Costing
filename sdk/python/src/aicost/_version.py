"""Version of the SDK, and of the wire format it emits.

These are separate numbers on purpose. ``__version__`` moves every release;
``WIRE_VERSION`` moves only when the span attributes change in a way the
enricher must know about. Customers pin the SDK and cannot be forced to
upgrade, so the server is required to keep enriching every wire version that
was ever shipped.
"""

__version__ = "0.1.0"

WIRE_VERSION = 1
