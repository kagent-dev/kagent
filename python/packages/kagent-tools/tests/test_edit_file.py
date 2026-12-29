"""Byte-level edit_file_content tests matching the Go runtime contract."""

import pytest

from kagent.tools import edit_file_content


def test_edit_file_preserves_crlf_on_single_line_edit(tmp_path):
    target = tmp_path / "script.ps1"
    target.write_bytes(b"$a = 1\r\n$b = 2\r\n$c = 3\r\n")

    result = edit_file_content(target, "$b = 2", "$b = 20")

    assert "1 occurrence(s)" in result
    assert target.read_bytes() == b"$a = 1\r\n$b = 20\r\n$c = 3\r\n"


def test_edit_file_preserves_lf_on_single_line_edit(tmp_path):
    target = tmp_path / "script.sh"
    target.write_bytes(b"a=1\nb=2\nc=3\n")

    result = edit_file_content(target, "b=2", "b=20")

    assert "1 occurrence(s)" in result
    assert target.read_bytes() == b"a=1\nb=20\nc=3\n"


def test_edit_file_preserves_mixed_line_endings(tmp_path):
    target = tmp_path / "mixed.txt"
    target.write_bytes(b"line 1\r\nline 2\nline 3\r\nline 4\r")

    edit_file_content(target, "line 2", "line two")

    assert target.read_bytes() == b"line 1\r\nline two\nline 3\r\nline 4\r"


def test_edit_file_multiline_edit_preserves_crlf(tmp_path):
    target = tmp_path / "script.ps1"
    target.write_bytes(b"$a = 1\r\n$b = 2\r\n$c = 3\r\n")

    result = edit_file_content(target, "$a = 1\r\n$b = 2", "$a = 10\r\n$b = 20")

    assert "1 occurrence(s)" in result
    assert target.read_bytes() == b"$a = 10\r\n$b = 20\r\n$c = 3\r\n"


def test_edit_file_multiline_edit_preserves_lf(tmp_path):
    target = tmp_path / "notes.txt"
    target.write_bytes(b"line 1\nold text\nline 3\nold text\nline 5\n")

    result = edit_file_content(target, "old text\nline 3", "new text\nline 3")

    assert "1 occurrence(s)" in result
    assert target.read_bytes() == b"line 1\nnew text\nline 3\nold text\nline 5\n"


def test_edit_file_multiline_lf_does_not_match_crlf_file(tmp_path):
    """Exact replacement matches Go's editFileContent without translating newlines."""
    target = tmp_path / "script.ps1"
    original = b"$a = 1\r\n$b = 2\r\n$c = 3\r\n"
    target.write_bytes(original)

    with pytest.raises(ValueError, match="old_string not found"):
        edit_file_content(target, "$a = 1\n$b = 2", "$a = 1\n$b = 20")

    assert target.read_bytes() == original


def test_edit_file_replace_all_preserves_crlf(tmp_path):
    target = tmp_path / "batch.bat"
    target.write_bytes(b"set FOO=1\r\nset BAR=2\r\nset FOO=3\r\n")

    result = edit_file_content(target, "FOO", "BAZ", replace_all=True)

    assert "2 occurrence(s)" in result
    assert target.read_bytes() == b"set BAZ=1\r\nset BAR=2\r\nset BAZ=3\r\n"


def test_edit_file_preserves_utf8_with_crlf(tmp_path):
    target = tmp_path / "utf8.txt"
    target.write_bytes("café\r\n世界\r\n".encode())

    edit_file_content(target, "café", "thé")

    assert target.read_bytes() == "thé\r\n世界\r\n".encode()


def test_edit_file_validation_errors_leave_file_untouched(tmp_path):
    target = tmp_path / "file.txt"
    original = b"dup\r\ndup\r\n"
    target.write_bytes(original)

    with pytest.raises(ValueError, match="old_string cannot be empty"):
        edit_file_content(target, "", "x")

    with pytest.raises(ValueError, match="must be different"):
        edit_file_content(target, "dup", "dup")

    with pytest.raises(ValueError, match="old_string not found"):
        edit_file_content(target, "missing", "x")

    with pytest.raises(ValueError, match="appears 2 times"):
        edit_file_content(target, "dup", "unique")

    assert target.read_bytes() == original


def test_edit_file_missing_file_raises_file_not_found(tmp_path):
    with pytest.raises(FileNotFoundError):
        edit_file_content(tmp_path / "missing.txt", "a", "b")
