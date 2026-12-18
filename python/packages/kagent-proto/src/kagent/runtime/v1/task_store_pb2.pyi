import a2a_pb2 as _a2a_pb2
from buf.validate import validate_pb2 as _validate_pb2
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class StoredTask(_message.Message):
    __slots__ = ("task", "version")
    TASK_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    task: _a2a_pb2.Task
    version: int
    def __init__(self, task: _Optional[_Union[_a2a_pb2.Task, _Mapping]] = ..., version: _Optional[int] = ...) -> None: ...

class TaskStoreServiceCreateTaskRequest(_message.Message):
    __slots__ = ("session_id", "task", "dispatch_id")
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    TASK_FIELD_NUMBER: _ClassVar[int]
    DISPATCH_ID_FIELD_NUMBER: _ClassVar[int]
    session_id: str
    task: _a2a_pb2.Task
    dispatch_id: str
    def __init__(self, session_id: _Optional[str] = ..., task: _Optional[_Union[_a2a_pb2.Task, _Mapping]] = ..., dispatch_id: _Optional[str] = ...) -> None: ...

class TaskStoreServiceCreateTaskResponse(_message.Message):
    __slots__ = ("version", "incremental_artifact_saves")
    VERSION_FIELD_NUMBER: _ClassVar[int]
    INCREMENTAL_ARTIFACT_SAVES_FIELD_NUMBER: _ClassVar[int]
    version: int
    incremental_artifact_saves: bool
    def __init__(self, version: _Optional[int] = ..., incremental_artifact_saves: _Optional[bool] = ...) -> None: ...

class TaskStoreServiceGetTaskRequest(_message.Message):
    __slots__ = ("session_id", "task_id")
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    session_id: str
    task_id: str
    def __init__(self, session_id: _Optional[str] = ..., task_id: _Optional[str] = ...) -> None: ...

class TaskStoreServiceGetTaskResponse(_message.Message):
    __slots__ = ("stored", "incremental_artifact_saves")
    STORED_FIELD_NUMBER: _ClassVar[int]
    INCREMENTAL_ARTIFACT_SAVES_FIELD_NUMBER: _ClassVar[int]
    stored: StoredTask
    incremental_artifact_saves: bool
    def __init__(self, stored: _Optional[_Union[StoredTask, _Mapping]] = ..., incremental_artifact_saves: _Optional[bool] = ...) -> None: ...

class TaskStoreServiceUpdateTaskRequest(_message.Message):
    __slots__ = ("session_id", "task", "expected_version", "event", "dispatch_id")
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    TASK_FIELD_NUMBER: _ClassVar[int]
    EXPECTED_VERSION_FIELD_NUMBER: _ClassVar[int]
    EVENT_FIELD_NUMBER: _ClassVar[int]
    DISPATCH_ID_FIELD_NUMBER: _ClassVar[int]
    session_id: str
    task: _a2a_pb2.Task
    expected_version: int
    event: _a2a_pb2.StreamResponse
    dispatch_id: str
    def __init__(self, session_id: _Optional[str] = ..., task: _Optional[_Union[_a2a_pb2.Task, _Mapping]] = ..., expected_version: _Optional[int] = ..., event: _Optional[_Union[_a2a_pb2.StreamResponse, _Mapping]] = ..., dispatch_id: _Optional[str] = ...) -> None: ...

class TaskStoreServiceUpdateTaskResponse(_message.Message):
    __slots__ = ("version", "incremental_artifact_saves")
    VERSION_FIELD_NUMBER: _ClassVar[int]
    INCREMENTAL_ARTIFACT_SAVES_FIELD_NUMBER: _ClassVar[int]
    version: int
    incremental_artifact_saves: bool
    def __init__(self, version: _Optional[int] = ..., incremental_artifact_saves: _Optional[bool] = ...) -> None: ...

class TaskStoreServiceListTasksRequest(_message.Message):
    __slots__ = ("session_id", "request")
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    REQUEST_FIELD_NUMBER: _ClassVar[int]
    session_id: str
    request: _a2a_pb2.ListTasksRequest
    def __init__(self, session_id: _Optional[str] = ..., request: _Optional[_Union[_a2a_pb2.ListTasksRequest, _Mapping]] = ...) -> None: ...

class TaskStoreServiceListTasksResponse(_message.Message):
    __slots__ = ("result",)
    RESULT_FIELD_NUMBER: _ClassVar[int]
    result: _a2a_pb2.ListTasksResponse
    def __init__(self, result: _Optional[_Union[_a2a_pb2.ListTasksResponse, _Mapping]] = ...) -> None: ...

class TaskStoreServiceSettleTaskRequest(_message.Message):
    __slots__ = ("session_id", "task_id", "version")
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    session_id: str
    task_id: str
    version: int
    def __init__(self, session_id: _Optional[str] = ..., task_id: _Optional[str] = ..., version: _Optional[int] = ...) -> None: ...

class TaskStoreServiceSettleTaskResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class TaskStoreServiceReportIdleRequest(_message.Message):
    __slots__ = ("session_id",)
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    session_id: str
    def __init__(self, session_id: _Optional[str] = ...) -> None: ...

class TaskStoreServiceReportIdleResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...
