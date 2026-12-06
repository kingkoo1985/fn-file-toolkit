"""按 fnzip 官方规范打包 fn-file-toolkit fpk（GNU tar、root 属主、mtime=0、manifest 带 app.tgz md5 checksum）。

用法：cd apps/fn-file-toolkit && python build_fpk.py。
说明：官方 fnpack 1.3.3 在本机 Windows 上 file.Sync() 恒报 Access denied（同盘/跨盘均失败），故沿用自制打包；fpk 外层结构（manifest+cmd/+config/+ICON+app.tgz）与 fnpack 输出一致，0.3.0 已在 NAS 验证可安装。
双架构：manifest platform=all，包内带 linux/amd64 与 linux/arm64 两份服务端二进制，cmd/main 按 uname -m 选择——x86 与 ARM 机型装同一个 fpk（fnzip 智能解压同款方案）。
"""
import hashlib
import io
import os
import shutil
import subprocess
import tarfile

PROJ_DIR = os.path.dirname(os.path.abspath(__file__))
VERSION = "1.0.7"
DIST_DIR = os.path.join(PROJ_DIR, "dist")
OUT = os.path.join(DIST_DIR, "fn-file-toolkit_%s.fpk" % VERSION)
# 双架构二进制（platform=all 单包通吃，cmd/main 按 uname -m 选择）：app/file-toolkit-<arch>
GOARCHES = ["amd64", "arm64"]
TOOLBOX_BINS = {a: os.path.join(PROJ_DIR, "app", "file-toolkit-" + a) for a in GOARCHES}


def run(cmd: list[str], cwd: str | None = None) -> None:
    exe = shutil.which(cmd[0])
    if exe is None:
        raise SystemExit("缺少命令：%s" % cmd[0])
    print("+", " ".join(cmd))
    subprocess.run([exe] + cmd[1:], cwd=cwd, check=True)


def build_web() -> None:
    """前端全量重打（vue-tsc 类型检查 + vite build 输出到 ../app/www）。
    任何人改过代码都一样——不信任上次构建的残留产物，每次打包前后端全量重建。"""
    run(["npm", "run", "build"], cwd=os.path.join(PROJ_DIR, "web"))


def build_go() -> None:
    """交叉编译 linux/amd64 + linux/arm64 双架构服务端二进制到 app/file-toolkit-<arch>（cmd/main 按
    uname -m 选择启动）。曾因本机未编译而打出缺二进制的空壳包，装上直接 502——编译并入打包流程根治。
    顺带清掉旧版无后缀残留 app/file-toolkit，防止陈旧二进制混入包内。"""
    for stale in [os.path.join(PROJ_DIR, "app", "file-toolkit")] + list(TOOLBOX_BINS.values()):
        if os.path.exists(stale):
            os.remove(stale)
    for arch in GOARCHES:
        env = dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH=arch)
        out = TOOLBOX_BINS[arch]
        print("+ go build linux/%s -> %s" % (arch, os.path.relpath(out, PROJ_DIR)))
        subprocess.run(["go", "build", "-o", out, "./src"], cwd=PROJ_DIR, env=env, check=True)


def verify_package(out_path: str) -> None:
    """打包后解包复核（fn-cloud-downloader 同款防线）：双架构服务端二进制与磁盘逐字节一致且带可执行位、
    前端 index.html 引用的 assets 都在包内——缺任一即视为坏包，拒绝交付。"""
    with tarfile.open(out_path, "r:gz") as tf:
        app_tgz = tf.extractfile("app.tgz").read()
        import gzip as _gzip

        with tarfile.open(fileobj=io.BytesIO(_gzip.decompress(app_tgz)), format=tarfile.GNU_FORMAT) as inner:
            names = {m.name: m for m in inner.getmembers()}
            for arch in GOARCHES:
                name = "file-toolkit-" + arch
                tb = names.get(name)
                if tb is None:
                    raise SystemExit("包内缺少服务端二进制 %s（曾因此打出 502 坏包）" % name)
                if not (tb.mode & 0o111):
                    raise SystemExit("%s 缺可执行位: %s" % (name, oct(tb.mode)))
                if inner.extractfile(name).read() != open(TOOLBOX_BINS[arch], "rb").read():
                    raise SystemExit("包内 %s 与磁盘源不一致" % name)
            index_html = inner.extractfile("www/index.html").read().decode("utf-8")
            import re

            for ref in re.findall(r"(?:src|href)=\"[^\"]*?assets/([^\"]+)\"", index_html):
                if "www/assets/" + ref not in names:
                    raise SystemExit("index.html 引用的前端产物不在包内: %s" % ref)
    print("+ 打包后复核通过（双架构 file-toolkit 字节一致且可执行 / 前端产物齐全）")


def build_app_tgz(app_dir: str) -> bytes:
    entries: list[tuple[str, bool, bytes | None]] = []
    for root, dirs, files in os.walk(app_dir):
        dirs[:] = [d for d in dirs if d not in ("__pycache__",)]
        for d in sorted(dirs):
            rel = os.path.relpath(os.path.join(root, d), app_dir).replace("\\", "/")
            entries.append((rel, True, None))
        for f in sorted(files):
            p = os.path.join(root, f)
            rel = os.path.relpath(p, app_dir).replace("\\", "/")
            entries.append((rel, False, open(p, "rb").read()))
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz", format=tarfile.GNU_FORMAT) as tf:
        for name, isdir, data in entries:
            ti = tarfile.TarInfo(name)
            ti.uid = ti.gid = 0
            ti.uname = ti.gname = "root"
            ti.mtime = 0
            ti.type = tarfile.DIRTYPE if isdir else tarfile.REGTYPE
            ti.mode = 0o755 if (isdir or name.startswith("file-toolkit")) else 0o644  # Go 双架构二进制需可执行位
            ti.size = 0 if isdir else len(data)
            if isdir:
                tf.addfile(ti)
            else:
                tf.addfile(ti, io.BytesIO(data))
    return buf.getvalue()


def main() -> None:
    build_web()
    build_go()
    os.makedirs(DIST_DIR, exist_ok=True)
    app_tgz = build_app_tgz(os.path.join(PROJ_DIR, "app"))
    manifest = open(os.path.join(PROJ_DIR, "manifest"), "rb").read().decode("utf-8")
    lines = [l for l in manifest.splitlines() if not l.strip().startswith("checksum")]
    lines.append("checksum              = " + hashlib.md5(app_tgz).hexdigest())
    manifest_bytes = ("\n".join(lines) + "\n").encode("utf-8")

    outer: list[tuple[str, bytes]] = [("manifest", manifest_bytes), ("LICENSE", open(os.path.join(PROJ_DIR, "LICENSE"), "rb").read())]
    for d in sorted(os.listdir(os.path.join(PROJ_DIR, "cmd"))):
        outer.append(("cmd/" + d, open(os.path.join(PROJ_DIR, "cmd", d), "rb").read()))
    for d in sorted(os.listdir(os.path.join(PROJ_DIR, "config"))):
        outer.append(("config/" + d, open(os.path.join(PROJ_DIR, "config", d), "rb").read()))
    outer.append(("ICON.PNG", open(os.path.join(PROJ_DIR, "ICON.PNG"), "rb").read()))
    outer.append(("ICON_256.PNG", open(os.path.join(PROJ_DIR, "ICON_256.PNG"), "rb").read()))
    outer.append(("app.tgz", app_tgz))

    with tarfile.open(OUT, "w:gz", format=tarfile.GNU_FORMAT) as tf:
        for name, data in outer:
            ti = tarfile.TarInfo(name)
            ti.uid = ti.gid = 0
            ti.uname = ti.gname = "root"
            ti.mtime = 0
            ti.type = tarfile.REGTYPE
            ti.mode = 0o755 if name.startswith("cmd/") else 0o644
            ti.size = len(data)
            tf.addfile(ti, io.BytesIO(data))
    print("built", OUT, os.path.getsize(OUT), "bytes")
    verify_package(OUT)


if __name__ == "__main__":
    main()
