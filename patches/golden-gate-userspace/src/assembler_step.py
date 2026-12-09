"""Select the root-controlled Go assembler for supported recipe operations."""
import os
from pathlib import Path


def assembler_step_tool():
    """Use the Go helper only when root controls its executable and path."""
    value = os.environ.get('HAO_ASSEMBLE_STEP_TOOL')
    if not value:
        return None
    tool = Path(value).resolve(strict=True)
    if tool.name != 'hao-assemble' or not tool.is_file():
        return None
    for item in (tool, *tool.parents):
        st = item.stat()
        if st.st_uid != 0 or st.st_mode & 0o022:
            return None
    return str(tool)
