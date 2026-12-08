"""content_items

Revision ID: 0001
Revises:
Create Date: 2026-12-08

"""

from collections.abc import Sequence

import sqlalchemy as sa
from alembic import op

revision: str = "0001"
down_revision: str | None = None
branch_labels: str | Sequence[str] | None = None
depends_on: str | Sequence[str] | None = None

_STATUSES = (
    "ingested",
    "filtered",
    "scripted",
    "voiced",
    "rendered",
    "published",
    "rejected",
    "failed",
)


def upgrade() -> None:
    op.create_table(
        "content_items",
        sa.Column("id", sa.BigInteger(), sa.Identity(), nullable=False),
        sa.Column("status", sa.String(length=9), nullable=False),
        sa.CheckConstraint(
            sa.column("status").in_(_STATUSES), name=op.f("ck_content_items_status")
        ),
        sa.PrimaryKeyConstraint("id", name=op.f("pk_content_items")),
    )


def downgrade() -> None:
    op.drop_table("content_items")
