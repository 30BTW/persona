"""Local pictures and files that larkx_send and larkx_send_dm send as the user. Pure and LarkAgentX-free: the connector
reads a file here for the confirmation card (actions.describe) and again, checked against what the card showed, for
the send (actions.do). Trusted reply hooks can also provide images. Only the backend uploads.

The path rules guard against an assistant mistake, a credential sent instead of a screenshot: they are no sandbox (the
program runs as the hub's user and can read what that user can), and the phone confirmation stays the real gate."""
import hashlib
import mimetypes
import os
import re
import stat
import struct
import unicodedata

KINDS = ("image", "file")
# Feishu's own client takes larger files; these keep one actions.do call short and the file in memory once.
IMAGE_MOST = 10 << 20
FILE_MOST = 30 << 20
PATH_MOST = 4096
NAME_MOST = 255
# Shown on the card: enough of the SHA-256 to tell two versions of a file apart at a glance.
DIGEST_SHOWN = 12

# Directories whose files are credentials or the hub's and this program's own state, by path component (any case).
SECRET_DIRS = frozenset((
    ".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".password-store", ".persona", ".larkx", ".lark-cli",
    ".claude", ".codex", "keychains",
))
# Pairs and triples of consecutive components, for credential stores inside an ordinary config directory.
SECRET_RUNS = (
    (".config", "gcloud"), (".config", "gh"), (".config", "op"), (".config", "shared-agent-config"),
    (".local", "share", "keyrings"), ("library", "keychains"), ("library", "cookies"),
)
# Whole system trees: devices, kernel state and system configuration are never a user's picture or document.
SYSTEM_ROOTS = ("/proc", "/sys", "/dev", "/run", "/etc", "/private/etc", "/var/run", "/private/var/run")
SECRET_NAMES = frozenset((
    ".netrc", "_netrc", ".git-credentials", ".npmrc", ".pypirc", ".pgpass", ".htpasswd", ".vault-token",
    ".boto", ".s3cfg", ".dockercfg",
    "credentials", "credentials.json", "credentials.toml", "credentials.db", "access_tokens.db",
    "secring.gpg", "trustdb.gpg",
    ".credentials.json", "auth.json", ".claude.json", ".claude-custom-oauth.json",
    "hub.json", "link.json", "tailcat.json", "tailcat-hub.json", "daemons.json", "manager.json",
    "relay.json", "relay.secret", "relay-tunnel.token", "devices.json", "mail_accounts.json",
    "secrets.env", "authorized_keys", "known_hosts", "shadow",
    "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "id_ecdsa_sk", "id_ed25519_sk",
    "larkx.db",
))
SECRET_SUFFIXES = (
    ".pem", ".key", ".p8", ".p12", ".pfx", ".jks", ".keystore", ".kdbx", ".keychain", ".keychain-db",
    ".gpg", ".asc", ".ppk", ".ovpn", ".token", ".secret", ".password",
)
# Credential basenames whose separator-delimited variants (e.g. hub.json.2026, hub.json-old, id_ed25519.pub)
# are also refused, aligned with server/internal/identity/transfer_secrets.go.
SECRET_VARIANT_PREFIXES = (
    "hub.json", "link.json", "tailcat.json", "tailcat-hub.json", "daemons.json", "manager.json",
    "relay.json", "relay.secret", "relay-tunnel.token", "devices.json", "mail_accounts.json",
    "larkx.db",
    "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "id_ecdsa_sk", "id_ed25519_sk",
)
_VIM_SWAP_SUFFIXES = (".swp", ".swo", ".swn", ".swx")
_NUMBERED_TILDE_RE = re.compile(r"\.?~[0-9]+~$")
_BACKUP_SUFFIX_RE = re.compile(
    r"(?:"
    r"\.(?:bak|backup|bkp|bk|orig|old|prev|save|sav|tmp|temp|copy|new|rej|part|partial|[0-9]+)"
    r"|[-_](?:bak|backup|bkp|bk|orig|old|prev|save|sav|tmp|temp|copy|new|[0-9]+)"
    r")$"
)
_CREDENTIAL_SUFFIX_RE = re.compile(
    r"(?:" + "|".join(re.escape(s) for s in SECRET_SUFFIXES) + r")(?:[.~-]|$)"
)

# Picture formats Feishu shows inline, by their first bytes: anything else goes as a file.
IMAGE_TYPES = (
    (b"\x89PNG\r\n\x1a\n", "image/png", "PNG"),
    (b"\xff\xd8\xff", "image/jpeg", "JPEG"),
    (b"GIF87a", "image/gif", "GIF"),
    (b"GIF89a", "image/gif", "GIF"),
    (b"BM", "image/bmp", "BMP"),
)


class MediaError(ValueError):
    """A local file that cannot be sent; the message says why and what to do, in the user's language."""


def media_args(args):
    """The media an action asks for, in sending order: [(kind, path)]. Raises MediaError for a malformed value."""
    out = []
    for kind in KINDS:
        value = args.get(kind)
        if value is None or value == "":
            continue
        if not isinstance(value, str) or not value.strip():
            raise MediaError("%s 要是一个本地文件的绝对路径" % kind)
        out.append((kind, value))
    return out


# The hub copies one approved file into this directory inside the extension's
# data directory so a sandboxed extension can read a host path it cannot see
# (the sandbox gives /tmp its own tmpfs and does not mount the home dir). Only
# files under this exact hub-managed directory are exempt from the private-data
# rule; any other path under the data directory stays refused.
RELAY_DIR = ".persona-media-relay"


def relay_roots(private):
    return tuple(os.path.realpath(os.path.join(root, RELAY_DIR))
                 for root in private if root)


def load(kind, path, private=(), *, hook_image=False, hook_image_roots=(), relay_roots=(), source_path=None):
    """The file at path as it will be sent: a dict with kind, path, name, size, mime, label, sha256, width/height for
    a picture, and data, its bytes. Read through one descriptor that refuses a symbolic link, so what is checked is
    what is read. private: directories (this program's data directory) nothing may be sent from."""
    if kind not in KINDS:
        raise MediaError("不支持的媒体类型：%s" % kind)
    full = _checked_path(path)
    real = os.path.realpath(full)
    in_hook_dir = (
        hook_image
        and kind == "image"
        and any(root and _inside(real, os.path.realpath(root)) for root in hook_image_roots)
        and not is_secret_filename(os.path.basename(real))
    )
    in_hub_relay = any(root and _inside(real, root) for root in relay_roots)
    if in_hub_relay:
        # The hub validated the frozen host source before copying into this
        # exact hub-managed directory. Re-run the extension's own source-path
        # policy as defense in depth; the staging directory itself lives under
        # the hub's .persona tree, so only the frozen source ancestors apply.
        _refuse_secret_name(os.path.basename(real))
        if source_path:
            source_real = os.path.realpath(source_path)
            _refuse_secret(source_path)
            _refuse_secret(source_real)
    elif not in_hook_dir:
        _refuse_secret(full)
        _refuse_secret(real)
    if not in_hook_dir:
        for root in private:
            if root and _inside(real, os.path.realpath(root)) and not in_hub_relay:
                raise MediaError("不能发送这个插件自己的数据（里面有登录凭据和聊天记录）：%s" % full)
    flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0) | getattr(os, "O_CLOEXEC", 0)
    try:
        fd = os.open(full, flags)
    except FileNotFoundError:
        raise MediaError("找不到这个文件：%s" % full) from None
    except IsADirectoryError:
        raise MediaError("这是一个目录，不是文件：%s" % full) from None
    except PermissionError:
        raise MediaError("没有权限读这个文件：%s" % full) from None
    except OSError as e:
        if os.path.islink(full):
            raise MediaError("这是一个符号链接，请直接给出它指向的文件：%s" % full) from None
        raise MediaError("打不开这个文件（%s）：%s" % (type(e).__name__, full)) from None
    most = IMAGE_MOST if kind == "image" else FILE_MOST
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise MediaError("这不是普通文件（目录、设备、管道等不能发）：%s" % full)
        if hook_image and (st.st_uid not in (0, os.getuid()) or st.st_mode & 0o022 or st.st_nlink != 1):
            raise MediaError("不安全的图片文件")
        if st.st_size <= 0:
            raise MediaError("这个文件是空的：%s" % full)
        if st.st_size > most:
            raise MediaError("%s太大了：%s，上限 %s：%s" % ("图片" if kind == "image" else "文件", human_size(st.st_size),
                                                     human_size(most), full))
        chunks, size = [], 0
        while size <= most:
            chunk = os.read(fd, min(1 << 20, most + 1 - size))
            if not chunk:
                break
            chunks.append(chunk)
            size += len(chunk)
    finally:
        os.close(fd)
    data = b"".join(chunks)
    if len(data) > most:
        raise MediaError("文件在读取时变大了，超过上限 %s：%s" % (human_size(most), full))
    if not data:
        raise MediaError("这个文件是空的：%s" % full)
    name = os.path.basename(full)
    out = {"kind": kind, "path": full, "name": name, "size": len(data), "data": data,
           "sha256": hashlib.sha256(data).hexdigest()}
    if kind == "image":
        found = image_type(data)
        if not found:
            raise MediaError("这不是 PNG、JPEG、GIF、WebP 或 BMP 图片，要按原文件发送请改用 file：%s" % full)
        out["mime"], out["label"] = found
        size = image_size(data)
        if size:
            out["width"], out["height"] = size
    else:
        out["mime"] = mimetypes.guess_type(name)[0] or ""
        out["label"] = out["mime"] or "未知类型"
    return out


def fingerprint(item):
    """What the card promised about one file, compared when it is sent."""
    return item["kind"], item["path"], item["size"], item["sha256"]


def card_lines(item):
    """The confirmation card's lines for one file, without its bytes."""
    head = "图片" if item["kind"] == "image" else "文件"
    facts = [item["label"]]
    if item.get("width") and item.get("height"):
        facts.append("%d×%d" % (item["width"], item["height"]))
    facts.append(human_size(item["size"]))
    return ["%s：%s（%s）" % (head, item["name"], "，".join(facts)),
            "  位置：%s" % item["path"],
            "  SHA-256：%s…" % item["sha256"][:DIGEST_SHOWN]]


def human_size(n):
    if n < 1024:
        return "%d 字节" % n
    for unit in ("KB", "MB", "GB"):
        n /= 1024.0
        if n < 1024 or unit == "GB":
            return "%.1f %s" % (n, unit)
    return "%.1f GB" % n


def image_type(data):
    """(mime, label) for a picture Feishu shows inline, or None."""
    for magic, mime, label in IMAGE_TYPES:
        if data.startswith(magic):
            return mime, label
    if len(data) >= 12 and data[:4] == b"RIFF" and data[8:12] == b"WEBP":
        return "image/webp", "WebP"
    return None


def image_size(data):
    """(width, height) read from a picture's header, or None when it cannot be read. Only for the card."""
    try:
        if data.startswith(b"\x89PNG\r\n\x1a\n") and data[12:16] == b"IHDR":
            return struct.unpack(">II", data[16:24])
        if data[:6] in (b"GIF87a", b"GIF89a"):
            return struct.unpack("<HH", data[6:10])
        if data.startswith(b"BM") and len(data) >= 26:
            width, height = struct.unpack("<ii", data[18:26])
            return abs(width), abs(height)
        if data[:4] == b"RIFF" and data[8:12] == b"WEBP":
            chunk = data[12:16]
            if chunk == b"VP8X":
                return (int.from_bytes(data[24:27], "little") + 1, int.from_bytes(data[27:30], "little") + 1)
            if chunk == b"VP8L":
                bits = int.from_bytes(data[21:25], "little")
                return (bits & 0x3FFF) + 1, ((bits >> 14) & 0x3FFF) + 1
            if chunk == b"VP8 ":
                width, height = struct.unpack("<HH", data[26:30])
                return width & 0x3FFF, height & 0x3FFF
        if data.startswith(b"\xff\xd8"):
            return _jpeg_size(data)
    except struct.error:
        return None
    return None


def _jpeg_size(data):
    i = 2
    while i + 9 < len(data):
        if data[i] != 0xFF:
            return None
        marker = data[i + 1]
        if marker == 0xFF:
            i += 1
            continue
        if marker in (0xD8, 0x01) or 0xD0 <= marker <= 0xD7:
            i += 2
            continue
        length = struct.unpack(">H", data[i + 2:i + 4])[0]
        # SOF0..SOF15, except DHT (C4), JPG (C8) and DAC (CC): height then width.
        if 0xC0 <= marker <= 0xCF and marker not in (0xC4, 0xC8, 0xCC):
            height, width = struct.unpack(">HH", data[i + 5:i + 9])
            return width, height
        i += 2 + length
    return None


def _checked_path(path):
    if not isinstance(path, str) or not path.strip():
        raise MediaError("要给出本地文件的绝对路径")
    if len(path) > PATH_MOST:
        raise MediaError("路径太长了")
    # A control character in a name could forge a line of the confirmation card.
    if any(unicodedata.category(char) in ("Cc", "Cf", "Zl", "Zp") for char in path):
        raise MediaError("路径里不能有换行、制表符或其他控制字符")
    if path.startswith("~/"):
        path = os.path.expanduser(path)
    if not os.path.isabs(path):
        raise MediaError("要用绝对路径（以 / 开头），不能是相对路径：%s" % path)
    full = os.path.normpath(path)
    name = os.path.basename(full)
    if not name or len(name.encode("utf-8", "surrogatepass")) > NAME_MOST:
        raise MediaError("文件名是空的或太长了：%s" % full)
    return full


def _secret_name_candidates(name):
    """Yield lowercase basename candidates after iteratively stripping backup/temp wrappers."""
    raw = (name or "").replace("\\", "/").strip().lower()
    base = raw.rsplit("/", 1)[-1]
    if not base:
        return ()
    seen = set()
    queue = [base]
    while queue:
        cur = queue.pop()
        if not cur or cur in seen:
            continue
        seen.add(cur)
        if len(cur) > 2 and cur.startswith("#") and cur.endswith("#"):
            queue.append(cur[1:-1])
        if len(cur) > 2 and cur.startswith(".#"):
            queue.append(cur[2:])
        match = _NUMBERED_TILDE_RE.search(cur)
        if match:
            queue.append(cur[: match.start()])
        if cur.endswith("~"):
            queue.append(cur.rstrip("~"))
        for swap_ext in _VIM_SWAP_SUFFIXES:
            if cur.endswith(swap_ext):
                trimmed = cur[: -len(swap_ext)]
                queue.append(trimmed)
                if trimmed.startswith(".") and len(trimmed) > 1:
                    queue.append(trimmed[1:])
        match = _BACKUP_SUFFIX_RE.search(cur)
        if match:
            queue.append(cur[: match.start()])
    return tuple(seen)


def first_secret_dir(parts, *, extra_dirs=()):
    """Return the first matched secret directory component or run, or None."""
    blocked_dirs = SECRET_DIRS if not extra_dirs else (SECRET_DIRS | frozenset(d.lower() for d in extra_dirs))
    lowered = tuple((part or "").strip().lower() for part in parts if part)
    for part in lowered:
        if part in blocked_dirs:
            return part
    for run in SECRET_RUNS:
        run_len = len(run)
        if any(lowered[i : i + run_len] == run for i in range(len(lowered) - run_len + 1)):
            return "/".join(run)
    return None


def is_secret_filename(name, *, extra_names=()):
    """Return True if basename `name` (or any backup/temp variant of it) is a credential or blocked file."""
    blocked_names = SECRET_NAMES if not extra_names else (SECRET_NAMES | frozenset(n.lower() for n in extra_names))
    for candidate in _secret_name_candidates(name):
        if (
            candidate in blocked_names
            or candidate in SECRET_DIRS
            or candidate.startswith(".env")
            or candidate.endswith(".env")
            or candidate.endswith(SECRET_SUFFIXES)
            or _CREDENTIAL_SUFFIX_RE.search(candidate) is not None
            or any(
                candidate == prefix
                or (candidate.startswith(prefix) and candidate[len(prefix)] in ".~-")
                for prefix in SECRET_VARIANT_PREFIXES
            )
        ):
            return True
    return False


def _refuse_secret_name(name):
    """The file-name half of _refuse_secret, for a hub-relayed copy whose host
    path was already validated before the copy was made."""
    if is_secret_filename(name):
        raise MediaError("这个文件看起来是密钥、证书或凭据，不能发送")


def _refuse_secret(path):
    lowered = path.replace("\\", "/").lower()
    for root in SYSTEM_ROOTS:
        if lowered == root or lowered.startswith(root + "/"):
            raise MediaError("不能发送系统目录里的文件")
    parts = [part for part in lowered.split("/") if part]
    name = parts[-1] if parts else ""
    dirs = parts[:-1]
    secret = first_secret_dir(dirs)
    if secret is not None:
        raise MediaError("不能发送 %s 目录里的文件，那里放的是密钥、登录凭据或程序自己的数据" % secret)
    if is_secret_filename(name):
        raise MediaError("这个文件看起来是密钥、证书或凭据，不能发送")


def _inside(path, root):
    root = root.rstrip(os.sep) or os.sep
    return path == root or path.startswith(root + os.sep)
