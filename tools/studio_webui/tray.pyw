"""Windows system-tray launcher for Feiyu Studio WebUI (no console window)."""
from __future__ import annotations

import ctypes
from datetime import datetime
import os
from pathlib import Path
import socket
import subprocess
import sys
import threading
import time
import webbrowser

from PIL import Image, ImageDraw
import pystray

REPO_ROOT = Path(__file__).resolve().parents[2]
APP_PY = Path(__file__).resolve().parent / "app.py"
ICO_PATH = Path(__file__).resolve().parent / "feiyu_studio.ico"
PYTHON_EXE = Path(sys.executable).with_name("python.exe")
if not PYTHON_EXE.is_file():
    PYTHON_EXE = Path(sys.executable)

DEFAULT_HOST = "127.0.0.1"
DEFAULT_PORT = 7865
OUTPUT_DIR = REPO_ROOT / "studio-out"
LOGS_DIR = OUTPUT_DIR
LOG_FILE = LOGS_DIR / "studio_tray.log"
PID_FILE = LOGS_DIR / "studio_server.pid"
TRAY_PID_FILE = LOGS_DIR / "studio_tray.pid"

MUTEX_NAME = "Global\\FeiyuStudioWebUITrayMutex"
ERROR_ALREADY_EXISTS = 183
CREATE_NO_WINDOW = getattr(subprocess, "CREATE_NO_WINDOW", 0x08000000)

NO_PROXY_VALUE = "ark.cn-beijing.volces.com,api.minimax.chat,127.0.0.1,localhost,::1"


def is_port_open(port: int, host: str = DEFAULT_HOST, timeout: float = 0.5) -> bool:
    """Return True if the local WebUI port is accepting TCP connections."""
    try:
        with socket.create_connection((host, port), timeout=timeout):
            return True
    except OSError:
        return False


def acquire_single_instance_mutex() -> tuple[int | None, bool]:
    """Acquire a named Windows mutex so only one tray instance runs at a time."""
    kernel32 = ctypes.windll.kernel32
    handle = kernel32.CreateMutexW(None, False, MUTEX_NAME)
    if not handle:
        return None, False
    return handle, kernel32.GetLastError() == ERROR_ALREADY_EXISTS


def build_process_env() -> dict[str, str]:
    """Build clean subprocess environment with compact NO_PROXY."""
    env = os.environ.copy()
    env["PYTHONUTF8"] = "1"
    env["PYTHONIOENCODING"] = "utf-8"
    env["NO_PROXY"] = NO_PROXY_VALUE
    env["no_proxy"] = NO_PROXY_VALUE
    return env


def kill_process_tree(pid: int) -> None:
    """Terminate a process and all its children silently on Windows."""
    if pid <= 0:
        return
    try:
        subprocess.run(
            ["taskkill", "/F", "/T", "/PID", str(pid)],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            stdin=subprocess.DEVNULL,
            creationflags=CREATE_NO_WINDOW,
            timeout=10,
        )
    except Exception:
        pass


def build_tray_icon() -> Image.Image:
    """Load feiyu_studio.ico or draw a clean geometric F icon."""
    if ICO_PATH.is_file():
        try:
            return Image.open(ICO_PATH).convert("RGBA").resize((64, 64), Image.Resampling.LANCZOS)
        except Exception:
            pass
    img = Image.new("RGBA", (64, 64), (0, 0, 0, 0))
    draw = ImageDraw.Draw(img)
    draw.rounded_rectangle((4, 4, 60, 60), radius=14, fill=(24, 24, 29, 255))
    draw.rounded_rectangle((4, 4, 60, 60), radius=14, outline=(210, 210, 220, 180), width=2)
    # Geometric F monogram
    draw.rectangle((21, 16, 27, 48), fill=(245, 244, 247, 255))
    draw.rectangle((21, 16, 44, 22), fill=(245, 244, 247, 255))
    draw.rectangle((21, 29, 39, 35), fill=(245, 244, 247, 255))
    return img


class StudioTrayManager:
    """Manage Feiyu Studio WebUI lifecycle from the Windows system tray."""

    def __init__(self, host: str = DEFAULT_HOST, port: int = DEFAULT_PORT) -> None:
        self.host = host
        self.port = port
        self.url = f"http://{host}:{port}"
        self._lock = threading.Lock()
        self._proc: subprocess.Popen | None = None
        self._log_handle = None
        self._stopping = False
        self._icon: pystray.Icon | None = None

    def start_server(self, open_browser_when_ready: bool = True) -> None:
        """Launch Studio WebUI silently and redirect logs."""
        with self._lock:
            if self._proc is not None and self._proc.poll() is None:
                return
            LOGS_DIR.mkdir(parents=True, exist_ok=True)
            if self._log_handle is not None:
                try:
                    self._log_handle.close()
                except Exception:
                    pass
                self._log_handle = None

            self._log_handle = open(LOG_FILE, "a", encoding="utf-8", errors="replace", buffering=1)
            ts = datetime.now().strftime("%Y-%m-%d %H:%M:%S")
            self._log_handle.write(f"\n===== Feiyu Studio Start [{ts}] =====\n")
            self._log_handle.flush()

            self._proc = subprocess.Popen(
                [str(PYTHON_EXE), "-u", str(APP_PY), "--host", self.host, "--port", str(self.port)],
                cwd=str(REPO_ROOT),
                env=build_process_env(),
                stdout=self._log_handle,
                stderr=subprocess.STDOUT,
                stdin=subprocess.DEVNULL,
                creationflags=CREATE_NO_WINDOW,
            )
            PID_FILE.write_text(str(self._proc.pid), encoding="utf-8")

        if open_browser_when_ready:
            threading.Thread(target=self._wait_and_open_browser, daemon=True).start()

    def stop_server(self) -> None:
        """Stop Studio WebUI process tree and clean up PID file."""
        with self._lock:
            pid = self._proc.pid if self._proc is not None else None
            if pid is None and PID_FILE.is_file():
                try:
                    pid = int(PID_FILE.read_text(encoding="utf-8").strip())
                except Exception:
                    pid = None
            if pid:
                kill_process_tree(pid)
            if self._proc is not None:
                try:
                    self._proc.wait(timeout=3)
                except Exception:
                    pass
                self._proc = None
            if self._log_handle is not None:
                try:
                    self._log_handle.close()
                except Exception:
                    pass
                self._log_handle = None
            if PID_FILE.is_file():
                try:
                    PID_FILE.unlink()
                except Exception:
                    pass

    def _wait_and_open_browser(self) -> None:
        deadline = time.monotonic() + 25.0
        while time.monotonic() < deadline and not self._stopping:
            with self._lock:
                proc = self._proc
            if proc is not None and proc.poll() is not None:
                return
            if is_port_open(self.port, self.host):
                webbrowser.open(self.url)
                return
            time.sleep(0.25)

    def open_webui(self, icon=None, item=None) -> None:
        webbrowser.open(self.url)

    def open_output_dir(self, icon=None, item=None) -> None:
        OUTPUT_DIR.mkdir(parents=True, exist_ok=True)
        os.startfile(str(OUTPUT_DIR))

    def open_log(self, icon=None, item=None) -> None:
        LOGS_DIR.mkdir(parents=True, exist_ok=True)
        if not LOG_FILE.is_file():
            LOG_FILE.write_text("", encoding="utf-8")
        os.startfile(str(LOG_FILE))

    def restart_server(self, icon=None, item=None) -> None:
        def _worker() -> None:
            self.stop_server()
            time.sleep(0.4)
            self.start_server(open_browser_when_ready=False)

        threading.Thread(target=_worker, daemon=True).start()

    def quit_app(self, icon=None, item=None) -> None:
        self._stopping = True
        self.stop_server()
        if TRAY_PID_FILE.is_file():
            try:
                TRAY_PID_FILE.unlink()
            except Exception:
                pass
        if self._icon is not None:
            self._icon.stop()

    def run(self) -> None:
        LOGS_DIR.mkdir(parents=True, exist_ok=True)
        TRAY_PID_FILE.write_text(str(os.getpid()), encoding="utf-8")
        self.start_server(open_browser_when_ready=True)
        menu = pystray.Menu(
            pystray.MenuItem(f"打开 Feiyu Studio ({self.host}:{self.port})", self.open_webui, default=True),
            pystray.MenuItem("打开输出目录", self.open_output_dir),
            pystray.MenuItem("重启服务", self.restart_server),
            pystray.MenuItem("查看日志", self.open_log),
            pystray.Menu.SEPARATOR,
            pystray.MenuItem("退出（停止服务）", self.quit_app),
        )
        self._icon = pystray.Icon("feiyu_studio", build_tray_icon(), "Feiyu Studio WebUI", menu)
        try:
            self._icon.run()
        finally:
            if not self._stopping:
                self.stop_server()
            if TRAY_PID_FILE.is_file():
                try:
                    TRAY_PID_FILE.unlink()
                except Exception:
                    pass


def main() -> int:
    mutex_handle, already_running = acquire_single_instance_mutex()
    if already_running:
        webbrowser.open(f"http://{DEFAULT_HOST}:{DEFAULT_PORT}")
        return 0
    manager = StudioTrayManager()
    try:
        manager.run()
    finally:
        if mutex_handle:
            ctypes.windll.kernel32.CloseHandle(mutex_handle)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
