"""Every error code of the AI has a text in plain words in the dashboard (P1-4)."""

from __future__ import annotations

import re
from pathlib import Path

from streamscale_intelligence.errors import CODES

TEXTS = Path(__file__).parents[3] / "dashboard/src/lib/aiErrors.ts"


def test_every_code_has_a_plain_text() -> None:
    known = set(re.findall(r"^ {2}(\w+):", TEXTS.read_text(), re.M))
    assert known | {"internal"} == set(CODES)  # "internal" has the general text
