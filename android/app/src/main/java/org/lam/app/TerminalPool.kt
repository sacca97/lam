package org.lam.app

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.os.Handler
import android.os.Looper
import android.widget.Toast
import com.termux.terminal.RemoteSession
import com.termux.terminal.TerminalColors
import com.termux.terminal.TerminalSession
import com.termux.terminal.TerminalSessionClient
import com.termux.terminal.TextStyle
import com.termux.view.TerminalView
import lammobile.Output
import lammobile.Terminal

/** One attached session: its emulator (scrollback) and its connection to the host. */
class Held(val name: String) {
    lateinit var remote: RemoteSession
    @Volatile var terminal: Terminal? = null
    private var attaching = false
    @Volatile var dead = false
    private var closed = false
    private var pendingCols = 0
    private var pendingRows = 0
    @Volatile var sentCols = 0
    @Volatile var sentRows = 0

    val output = object : Output {
        override fun onOutput(data: ByteArray) = remote.feed(data)
        override fun onInputRejected(reason: String) = Pool.showInputWarning(name, reason)
        override fun onClosed(reason: String) {
            synchronized(this@Held) {
                dead = true
                terminal = null
            }
            remote.feed("\r\n\u001b[2m[session closed: $reason]\u001b[0m\r\n".toByteArray())
        }
    }

    /** Attaches on the first size and resizes afterwards. Call from any thread. */
    @Synchronized
    fun sized(cols: Int, rows: Int) {
        val client = Conn.client ?: return
        val t = terminal
        if (t == null) {
            if (dead) return
            if (attaching) {
                pendingCols = cols
                pendingRows = rows
                return
            }
            attaching = true
            pendingCols = 0
            pendingRows = 0
            Thread {
                try {
                    val attached = client.attach(name, cols.toLong(), rows.toLong(), output)
                    val stale = synchronized(this) {
                        attaching = false
                        if (!closed && !dead) {
                            sentCols = cols
                            sentRows = rows
                            terminal = attached
                            if (pendingCols > 0 && pendingRows > 0 && (pendingCols != cols || pendingRows != rows)) {
                                val rCols = pendingCols
                                val rRows = pendingRows
                                sentCols = rCols
                                sentRows = rRows
                                resizer.execute { runCatching { attached.resize(rCols.toLong(), rRows.toLong()) } }
                            }
                            pendingCols = 0
                            pendingRows = 0
                            false
                        } else {
                            pendingCols = 0
                            pendingRows = 0
                            true
                        }
                    }
                    // Evicted while attaching: nobody will close it later.
                    if (stale) {
                        runCatching { attached.close() }
                    }
                } catch (e: Exception) {
                    synchronized(this) {
                        dead = true
                        attaching = false
                        pendingCols = 0
                        pendingRows = 0
                    }
                    remote.feed("\r\n[attach failed: ${e.message}]\r\n".toByteArray())
                } finally {
                    synchronized(this) { attaching = false }
                }
            }.start()
        } else if (cols != sentCols || rows != sentRows) {
            sentCols = cols
            sentRows = rows
            resizer.execute { runCatching { t.resize(cols.toLong(), rows.toLong()) } }
        }
    }

    @Synchronized
    fun close() {
        closed = true
        val t = terminal
        terminal = null
        remote.close()
        if (t != null) Thread { runCatching { t.close() } }.start()
    }
}

/** Resizes run one after the other, so the host ends at the last size asked for. */
private val resizer = java.util.concurrent.Executors.newSingleThreadExecutor { r -> Thread(r, "lam-resize").apply { isDaemon = true } }

/**
 * Attached sessions, kept for the life of the process so that switching back is
 * instant with scrollback intact. At most [MAX]; the least recently used goes first.
 */
object Pool {
    const val MAX = 8

    private val held = LinkedHashMap<String, Held>(16, 0.75f, true)
    private lateinit var appContext: Context
    private val main = Handler(Looper.getMainLooper())

    fun showInputWarning(name: String, reason: String) {
        main.post { Toast.makeText(appContext, "$name: $reason", Toast.LENGTH_SHORT).show() }
    }

    /** The view currently showing a session, if any. */
    @Volatile var view: TerminalView? = null

    fun init(context: Context) {
        appContext = context.applicationContext
        // lam's dark palette instead of Termux's black and white.
        val scheme = TerminalColors.COLOR_SCHEME.mDefaultColors
        scheme[TextStyle.COLOR_INDEX_BACKGROUND] = TerminalPalette.bg
        scheme[TextStyle.COLOR_INDEX_FOREGROUND] = TerminalPalette.text
        scheme[TextStyle.COLOR_INDEX_CURSOR] = TerminalPalette.accent
    }

    @Synchronized
    fun get(name: String): Held {
        held[name]?.let { h ->
            if (!h.dead) return h
            h.close()
            held.remove(name)
        }
        val h = Held(name)
        h.remote = RemoteSession(client, { data, off, n ->
            val t = h.terminal
            if (t != null) runCatching { t.write(data.copyOfRange(off, off + n)) }
        }, 80, 24, 5000)
        held[name] = h
        while (held.size > MAX) {
            val eldest = held.keys.first { it != name }
            held.remove(eldest)?.close()
        }
        return h
    }

    @Synchronized
    fun closeAll() {
        held.values.forEach { it.close() }
        held.clear()
    }

    private val client = object : TerminalSessionClient {
        override fun onTextChanged(changedSession: TerminalSession) {
            view?.let { if (it.currentSession === changedSession) it.onScreenUpdated() }
        }

        override fun onTitleChanged(changedSession: TerminalSession) {}
        override fun onSessionFinished(finishedSession: TerminalSession) {}
        override fun onCopyTextToClipboard(session: TerminalSession, text: String?) {
            (appContext.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager)
                .setPrimaryClip(ClipData.newPlainText("lam", text ?: ""))
        }

        override fun onPasteTextFromClipboard(session: TerminalSession?) {
            val cm = appContext.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
            val clip = cm.primaryClip
            val text = if (clip != null && clip.itemCount > 0) clip.getItemAt(0)?.coerceToText(appContext)?.toString() else null
            if (!text.isNullOrEmpty()) session?.emulator?.paste(text)
        }

        override fun onBell(session: TerminalSession) {}
        override fun onColorsChanged(session: TerminalSession) {}
        override fun onTerminalCursorStateChange(state: Boolean) {}
        override fun getTerminalCursorStyle(): Int? = null
        override fun logError(tag: String?, message: String?) {}
        override fun logWarn(tag: String?, message: String?) {}
        override fun logInfo(tag: String?, message: String?) {}
        override fun logDebug(tag: String?, message: String?) {}
        override fun logVerbose(tag: String?, message: String?) {}
        override fun logStackTraceWithMessage(tag: String?, message: String?, e: Exception?) {}
        override fun logStackTrace(tag: String?, e: Exception?) {}
    }
}
