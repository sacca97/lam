package org.lam.app

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import lammobile.Client

/** The connection shared by the screens. */
object Conn {
    @Volatile var client: Client? = null
        private set
    @Volatile var label: String = ""
        private set

    private val _connected = MutableStateFlow(false)
    val connected: StateFlow<Boolean> = _connected.asStateFlow()

    fun open(client: Client, label: String) {
        close()
        this.client = client
        this.label = label
        _connected.value = true
    }

    fun close() {
        val c = client
        client = null
        _connected.value = false
        Pool.closeAll()
        if (c != null) Thread { runCatching { c.close() } }.start()
    }
}

internal fun Client.sessionItems(): List<SessionItem> {
    val l = sessions()
    return (0 until l.len().toInt()).map {
        val s = l.get(it.toLong())
        SessionItem(s.name, s.folder, s.command, s.active, s.unread, s.blocked, s.label.ifEmpty { s.name })
    }
}
