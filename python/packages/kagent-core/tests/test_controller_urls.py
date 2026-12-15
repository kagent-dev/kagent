import pytest

from kagent.core._grpc import AsyncControllerClient, _target_from_url


@pytest.mark.parametrize(
    ("url", "target", "secure"),
    [
        ("http://localhost:8083", "localhost:8083", False),
        ("https://api.example.com", "api.example.com", True),
    ],
)
def test_target_from_url(url: str, target: str, secure: bool) -> None:
    assert _target_from_url(url) == (target, secure)


def test_target_from_url_rejects_paths() -> None:
    with pytest.raises(ValueError, match="scheme and authority"):
        _target_from_url("https://api.example.com/path")


@pytest.mark.asyncio
async def test_controller_calls_request_actor_jwt_without_user_token() -> None:
    client = AsyncControllerClient("http://controller.test:8084")
    options = await client.call_options()
    assert dict(options["metadata"])["authorization"] == "Bearer placeholder"


@pytest.mark.parametrize(
    ("ca_bundle", "roots"),
    [
        (b"egress-interception-ca", b"egress-interception-ca"),
        (None, None),
    ],
    ids=["SSL_CERT_FILE set", "SSL_CERT_FILE unset"],
)
def test_secure_controller_channel_trusts_ssl_cert_file(monkeypatch, tmp_path, ca_bundle, roots) -> None:
    """Inside an Actor the HTTPS peer is the egress gateway, trusted only through SSL_CERT_FILE."""
    from kagent.core import _grpc

    if ca_bundle is None:
        monkeypatch.delenv("SSL_CERT_FILE", raising=False)
    else:
        ca_file = tmp_path / "ca.pem"
        ca_file.write_bytes(ca_bundle)
        monkeypatch.setenv("SSL_CERT_FILE", str(ca_file))
    seen = {}

    def ssl_channel_credentials(root_certificates=None):
        seen["roots"] = root_certificates
        return "credentials"

    def secure_channel(target, credentials, options=None):
        seen["target"], seen["credentials"] = target, credentials
        return "channel"

    monkeypatch.setattr(_grpc.grpc, "ssl_channel_credentials", ssl_channel_credentials)
    monkeypatch.setattr(_grpc.grpc.aio, "secure_channel", secure_channel)

    assert AsyncControllerClient("https://kagent-controller.kagent.svc:8444").channel == "channel"
    assert seen == {"roots": roots, "target": "kagent-controller.kagent.svc:8444", "credentials": "credentials"}


def test_secure_controller_channel_rejects_an_empty_ssl_cert_file(monkeypatch, tmp_path) -> None:
    """An empty bundle must not fall back to gRPC's public roots."""
    ca_file = tmp_path / "ca.pem"
    ca_file.write_bytes(b"\n")
    monkeypatch.setenv("SSL_CERT_FILE", str(ca_file))

    with pytest.raises(ValueError, match="contains no certificates"):
        _ = AsyncControllerClient("https://kagent-controller.kagent.svc:8444").channel
