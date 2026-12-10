"""S3-compatible object storage (MinIO locally). Only generic S3 calls."""

from __future__ import annotations

import hashlib
from typing import Protocol

import boto3
from botocore.config import Config as BotoConfig
from botocore.exceptions import BotoCoreError, ClientError

from .errors import InfraError


def object_prefix(job_id: str, source_id: str, attempt: int) -> str:
    return f"extraction/v1/{job_id}/{source_id}/attempt-{attempt}"


OBJECTS_PREFIX = "extraction/v1/objects/"


def owner_dir(owner: str) -> str:
    """A stable directory per owner that does not reveal the owner ID."""
    return hashlib.sha256(owner.encode()).hexdigest()[:16]


def cas_key(owner: str, sha256_hex: str) -> str:
    """Content-addressed key (Phase 10.2): one stored copy per owner and content."""
    return f"{OBJECTS_PREFIX}{owner_dir(owner)}/{sha256_hex}"


class ObjectStore(Protocol):
    bucket: str

    def put(self, key: str, data: bytes, content_type: str, metadata: dict[str, str] | None = None) -> None: ...

    def ping(self) -> None: ...


class S3Store:
    def __init__(self, endpoint: str, region: str, bucket: str, access_key: str, secret_key: str) -> None:
        self.bucket = bucket
        self._s3 = boto3.client(
            "s3",
            endpoint_url=endpoint,
            region_name=region,
            aws_access_key_id=access_key,
            aws_secret_access_key=secret_key,
            config=BotoConfig(
                s3={"addressing_style": "path"},
                connect_timeout=3,
                read_timeout=20,
                retries={"max_attempts": 3, "mode": "standard"},
            ),
        )

    def put(self, key: str, data: bytes, content_type: str, metadata: dict[str, str] | None = None) -> None:
        try:
            self._s3.put_object(
                Bucket=self.bucket, Key=key, Body=data, ContentType=content_type, Metadata=metadata or {}
            )
        except (BotoCoreError, ClientError) as exc:
            raise InfraError("s3", exc) from exc

    def ping(self) -> None:
        try:
            self._s3.head_bucket(Bucket=self.bucket)
        except (BotoCoreError, ClientError) as exc:
            raise InfraError("s3", exc) from exc


class MemoryStore:
    """In-memory store for unit tests."""

    def __init__(self, bucket: str = "test-bucket") -> None:
        self.bucket = bucket
        self.objects: dict[str, tuple[bytes, str, dict[str, str]]] = {}
        self.fail: BaseException | None = None

    def put(self, key: str, data: bytes, content_type: str, metadata: dict[str, str] | None = None) -> None:
        if self.fail is not None:
            raise InfraError("s3", self.fail)
        self.objects[key] = (data, content_type, metadata or {})

    def ping(self) -> None:
        if self.fail is not None:
            raise InfraError("s3", self.fail)
