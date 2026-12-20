"""Import only the memory embedding credential into an existing local stack.

Never rotates database/auth/model credentials or loads unrelated dotenv values.
"""
import argparse
import os
from pathlib import Path
import re
import tempfile

ROOT = Path(__file__).resolve().parent.parent
KEY = 'DASHSCOPE_API_KEY'


def read_embedding_key(source: Path) -> str:
    matches = []
    for line in source.read_text(encoding='utf-8-sig').splitlines():
        match = re.fullmatch(r'\s*(?:export\s+)?DASHSCOPE_API_KEY\s*=\s*(.*?)\s*', line)
        if match:
            value = match[1]
            if len(value) >= 2 and value[0] == value[-1] and value[0] in {'"', "'"}:
                value = value[1:-1]
            matches.append(value)
    if len(matches) != 1 or not matches[0] or len(matches[0]) > 8192 or any(c.isspace() or ord(c) < 32 for c in matches[0]):
        raise ValueError('missing_or_invalid_embedding_key')
    return matches[0]


def add_key(configuration: str, key: str) -> str:
    lines = configuration.splitlines(keepends=True)
    existing = [line.partition('=')[2].strip() for line in lines if line.startswith(KEY + '=')]
    if existing:
        if len(existing) == 1 and existing[0] == key:
            return configuration
        raise ValueError('existing_embedding_key_not_overwritten')
    newline = '\r\n' if '\r\n' in configuration else '\n'
    return configuration + ('' if configuration.endswith(('\n', '\r')) else newline) + KEY + '=' + key + newline


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--from-env', required=True, type=Path)
    args = parser.parse_args()
    target = ROOT / 'deploy/.local/runtime.env'
    try:
        original = target.read_bytes()
        updated = add_key(original.decode('utf-8'), read_embedding_key(args.from_env)).encode('utf-8')
        if original != updated:
            descriptor, temporary = tempfile.mkstemp(prefix='runtime-memory-', suffix='.tmp', dir=target.parent)
            try:
                with os.fdopen(descriptor, 'wb') as stream:
                    stream.write(updated)
                    stream.flush()
                    os.fsync(stream.fileno())
                os.replace(temporary, target)
            finally:
                Path(temporary).unlink(missing_ok=True)
        print('Memory embedding credential configured; all other settings preserved. Recreate Runtime to apply.')
        return 0
    except (ValueError, OSError, UnicodeError):
        print('Memory configuration not changed: source/target invalid or existing credential differs.')
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
