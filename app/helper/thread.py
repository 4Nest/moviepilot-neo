"""全局线程池辅助工具，自动通过 contextvars 跨线程传播日志与多语言上下文。"""

from concurrent.futures import ThreadPoolExecutor
import contextvars

from app.core.config import settings
from app.utils.singleton import Singleton


class ThreadHelper(metaclass=Singleton):
    """
    线程池管理，提交任务时自动拷贝并传播当前线程的 ContextVar 上下文。
    """

    def __init__(self):
        self.pool = ThreadPoolExecutor(max_workers=settings.CONF.threadpool)

    def submit(self, func, *args, **kwargs):
        """
        提交任务到全局线程池，并沿用调用方的 ContextVar 上下文（含 LogContext 与 Locale）。

        :param func: 待执行的可调用对象
        :param args: 位置参数
        :param kwargs: 关键字参数
        :return: 任务 Future 对象
        """
        ctx = contextvars.copy_context()
        return self.pool.submit(ctx.run, func, *args, **kwargs)

    def shutdown(self):
        """
        关闭线程池
        """
        self.pool.shutdown()
