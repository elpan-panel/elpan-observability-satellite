package id.elpan.satellite

import android.Manifest
import android.app.Activity
import android.app.AlertDialog
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Typeface
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import android.text.InputType
import android.util.Log
import android.view.View
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.Switch
import android.widget.TextView
import android.widget.Toast
import id.elpan.satellite.mobile.Mobile
import org.json.JSONObject
import java.text.SimpleDateFormat
import java.time.OffsetDateTime
import java.util.Date
import java.util.Locale
import java.util.concurrent.Executors

/**
 * The first-run privacy notice, then the one screen: the central server
 * (typed in, or scanned from the QR code `./obsctl satellite qr` prints),
 * Register, the registration (pairing code while
 * waiting for approval), the mode, an available update, and per network
 * the current ISP, the last round and each target's last result, and the
 * data used this month.
 *
 * Debug builds only, for a test over adb without taps:
 *   am start -n id.elpan.satellite/.MainActivity --ez accept_privacy true \
 *     --es endpoint https://obs.example.net --es mode background|dedicated
 */
class MainActivity : Activity() {

    private lateinit var endpoint: EditText
    private lateinit var register: Button
    private lateinit var status: TextView
    private lateinit var dedicated: Switch
    private lateinit var notice: TextView
    private lateinit var battery: Button
    private lateinit var power: TextView
    private lateinit var appSettings: Button
    private lateinit var lastRun: TextView
    private lateinit var update: TextView
    private lateinit var download: Button
    private lateinit var networks: TextView
    private val ui = Handler(Looper.getMainLooper())
    private val worker = Executors.newSingleThreadExecutor()
    private var resumed = false
    private var main = false

    private val pad get() = (16 * resources.displayMetrics.density).toInt()

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (BuildConfig.DEBUG && intent?.getBooleanExtra("accept_privacy", false) == true) {
            Satellite.acceptPrivacy(this)
        }
        if (Satellite.privacyAccepted(this)) showMain() else showPrivacy()
    }

    // ---- the first-run notice (reachability plan §5) ----

    private fun showPrivacy() {
        main = false
        val title = TextView(this).apply {
            text = "Before you start"
            textSize = 22f
        }
        val body = TextView(this).apply {
            textSize = 16f
            setPadding(0, pad, 0, pad)
            text = """
This app checks whether the web servers your operator looks after can be reached from your phone's networks: your mobile network, and your Wi-Fi while you are connected to one. It sends the results to your operator's monitoring server, the address you enter on the next screen.

What it sends:
• whether each of our servers answered, and how quickly;
• which internet provider each network uses (worked out from the address the test came from; the address itself is not kept);
• your mobile carrier's name and code, and whether a result came over mobile data or Wi-Fi;
• the phone's make and model, and this app's version.

What it never sends:
• your location;
• your phone number, your contacts, or anything about your other apps or what you do on the internet;
• your address as a label: the server looks up the provider and throws the address away.

Mobile data: the app tests your mobile network on purpose, even while you are on Wi-Fi, so it uses some mobile data: tens of kilobytes per test, a few megabytes a day in the background. The server sets a monthly limit, and the main screen shows how much was used this month.

Nothing is sent until you tap Register on the next screen. To stop, uninstall the app.
""".trim()
        }
        val ok = Button(this).apply {
            text = "OK"
            setOnClickListener {
                Satellite.acceptPrivacy(this@MainActivity)
                showMain()
                if (resumed) enterMain()
            }
        }
        val col = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(pad, pad, pad, pad)
            addView(title)
            addView(body)
            addView(ok)
        }
        setContentView(ScrollView(this).apply { fitsSystemWindows = true; addView(col) })
    }

    // ---- the main screen ----

    private fun showMain() {
        main = true
        val title = TextView(this).apply {
            text = "${getString(R.string.app_name)} ${BuildConfig.VERSION_NAME}"
            textSize = 20f
        }
        update = TextView(this).apply { textSize = 15f; visibility = View.GONE }
        download = Button(this).apply {
            text = "Download the update"
            visibility = View.GONE
            setOnClickListener {
                UpdateCheck.available(this@MainActivity)?.let {
                    startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(it.url)))
                }
            }
        }
        val label = TextView(this).apply { text = "Central server"; setPadding(0, pad / 2, 0, 0) }
        endpoint = EditText(this).apply {
            hint = "https://obs.example.net"
            inputType = InputType.TYPE_TEXT_VARIATION_URI
            setSingleLine()
            setText(Satellite.endpoint(this@MainActivity))
        }
        register = Button(this).apply {
            setOnClickListener { saveEndpoint(endpoint.text.toString()) }
        }
        val scan = Button(this).apply {
            text = "Scan QR"
            setOnClickListener { scanQR() }
            visibility = if (scanIntent().resolveActivity(packageManager) != null) View.VISIBLE else View.GONE
        }
        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            addView(register)
            addView(scan)
        }
        status = TextView(this).apply { textSize = 15f; setPadding(0, pad / 2, 0, pad / 2) }
        dedicated = Switch(this).apply {
            text = "Dedicated mode: runs all the time with a notification, at the server's interval; for a spare phone on a charger. Off: in the background every 15 minutes."
        }
        notice = TextView(this).apply { textSize = 13f; visibility = View.GONE }
        power = TextView(this).apply { textSize = 13f; setPadding(0, pad / 2, 0, 0) }
        battery = Button(this).apply {
            text = "Let it measure in the background"
            setOnClickListener { requestBatteryExemption() }
        }
        appSettings = Button(this).apply {
            text = "Open the app's settings (battery)"
            setOnClickListener {
                startActivity(Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:$packageName")))
            }
            visibility = if (samsung) View.VISIBLE else View.GONE
        }
        lastRun = TextView(this).apply { textSize = 13f; visibility = View.GONE }
        networks = TextView(this).apply {
            typeface = Typeface.MONOSPACE
            textSize = 12f
            setTextIsSelectable(true)
            setPadding(0, pad / 2, 0, 0)
        }
        val licenses = Button(this).apply {
            text = "Open-source licenses"
            setOnClickListener { startActivity(Intent(this@MainActivity, LicensesActivity::class.java)) }
        }
        val col = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(pad, pad, pad, pad)
            addView(title)
            addView(update)
            addView(download)
            addView(label)
            addView(endpoint)
            addView(row)
            addView(status)
            addView(dedicated)
            addView(notice)
            addView(lastRun)
            addView(power)
            addView(battery)
            addView(appSettings)
            addView(networks)
            addView(licenses)
        }
        setContentView(ScrollView(this).apply { fitsSystemWindows = true; addView(col) })
        syncControls()
        if (BuildConfig.DEBUG) handleIntent(intent)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        if (BuildConfig.DEBUG && main) handleIntent(intent)
    }

    /** Debug builds: --es endpoint … (registers) --es mode background|dedicated. */
    private fun handleIntent(i: Intent?) {
        val e = i?.getStringExtra("endpoint")
        val m = i?.getStringExtra("mode")
        if (m == Satellite.MODE_BACKGROUND || m == Satellite.MODE_DEDICATED) Satellite.setMode(this, m)
        if (e != null) {
            endpoint.setText(e)
            saveEndpoint(e)
        } else if (m != null) {
            worker.execute { Satellite.apply(this) }
        }
        syncControls()
    }

    private fun syncControls() {
        register.text = if (Satellite.joined(this)) "Save" else "Register"
        dedicated.setOnCheckedChangeListener(null)
        dedicated.isChecked = Satellite.mode(this) == Satellite.MODE_DEDICATED
        dedicated.setOnCheckedChangeListener { _, on -> onDedicatedSwitch(on) }
    }

    private fun notificationsAllowed() = Build.VERSION.SDK_INT < 33 ||
        checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED

    /** Dedicated mode needs its notification: ask first (Android 13+), then switch either way. */
    private fun onDedicatedSwitch(on: Boolean) {
        if (on && !notificationsAllowed()) {
            requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), REQ_NOTIFICATIONS)
            return // onRequestPermissionsResult switches
        }
        setMode(on)
    }

    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<out String>, grantResults: IntArray) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode != REQ_NOTIFICATIONS) return
        // Denied: dedicated mode still runs; only its notification is hidden.
        setMode(true)
    }

    private fun setMode(on: Boolean) {
        Satellite.setMode(this, if (on) Satellite.MODE_DEDICATED else Satellite.MODE_BACKGROUND)
        syncControls()
        worker.execute {
            Satellite.apply(this)
            Satellite.registerNow(this)
        }
        refresh()
    }

    private fun saveEndpoint(raw: String) {
        val e = raw.trim().trimEnd('/')
        try {
            Mobile.checkEndpoint(e)
        } catch (x: Exception) {
            Toast.makeText(this, x.message, Toast.LENGTH_LONG).show()
            return
        }
        Satellite.setEndpoint(this, e)
        Satellite.join(this)
        Log.i(Satellite.TAG, "register with $e")
        syncControls()
        worker.execute {
            Satellite.apply(this)
            Satellite.registerNow(this)
        }
        refresh()
    }

    private fun scanIntent() = Intent("com.google.zxing.client.android.SCAN").putExtra("SCAN_MODE", "QR_CODE_MODE")

    @Suppress("DEPRECATION")
    private fun scanQR() {
        try {
            startActivityForResult(scanIntent(), REQ_SCAN)
        } catch (e: Exception) {
            Toast.makeText(this, "No QR scanner app: type the address", Toast.LENGTH_LONG).show()
        }
    }

    @Deprecated("Activity result API of the platform Activity")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode == REQ_SCAN && resultCode == RESULT_OK) {
            data?.getStringExtra("SCAN_RESULT")?.let { endpoint.setText(it.trim()) }
        }
    }

    private val samsung get() = Build.MANUFACTURER.equals("samsung", ignoreCase = true)

    /** One line of why, then Android's own dialog. */
    private fun requestBatteryExemption() {
        AlertDialog.Builder(this)
            .setTitle("Measure in the background")
            .setMessage("Android holds back apps you do not open, and this one would then measure about once a day. Allowing it to ignore battery optimisation keeps it measuring every 15 minutes (a few seconds each time).")
            .setPositiveButton("Continue") { _, _ ->
                startActivity(Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:$packageName")))
            }
            .setNegativeButton("Not now", null)
            .show()
    }

    override fun onResume() {
        super.onResume()
        resumed = true
        if (main) enterMain()
    }

    private fun enterMain() {
        worker.execute {
            if (Satellite.mode(this) == Satellite.MODE_BACKGROUND && Satellite.config(this) != null) {
                Background.ensureAlarm(this) // the chain again, if an alarm was dropped
            }
            Satellite.registerNow(this)
            UpdateCheck.maybeCheck(this)
        }
        tick()
    }

    override fun onPause() {
        resumed = false
        super.onPause()
    }

    private fun tick() {
        if (!resumed || !main) return
        refresh()
        ui.postDelayed({ tick() }, 2000)
    }

    private fun refresh() {
        if (!main) return
        val ded = dedicated.isChecked
        val exempt = Background.exempt(this)
        battery.visibility = if (!exempt) View.VISIBLE else View.GONE
        power.text = (if (exempt) "Battery optimisation: off for this app (it can measure in the background)."
        else "Battery optimisation: on for this app, so Android may let it measure only rarely. Tap below.") +
            (if (samsung) "\nOn Samsung also: Settings › Apps › Elpan Satellite › Battery › Unrestricted, and keep it out of \"Sleeping apps\" (Battery › Background usage limits)." else "")
        if (!ded && Satellite.config(this) != null) {
            val (at, result, trigger) = Background.last(this)
            val age = System.currentTimeMillis() - at
            val sb = StringBuilder()
            sb.append(if (at == 0L) "No background round yet." else
                "Last background round: ${SimpleDateFormat("d MMM HH:mm", Locale.getDefault()).format(Date(at))} ($result, $trigger).")
            if (at != 0L && age > Background.STALE_MS) {
                sb.append("\nNone for over an hour: Android is probably holding the app back (battery restriction). " +
                    "Allow it to ignore battery optimisation" + (if (samsung) ", set its battery use to Unrestricted, and keep it out of Sleeping apps." else "."))
                lastRun.setTextColor(0xFFC62828.toInt())
            } else {
                lastRun.setTextColor(status.currentTextColor)
            }
            lastRun.text = sb
            lastRun.visibility = View.VISIBLE
        } else {
            lastRun.visibility = View.GONE
        }
        if (ded && !notificationsAllowed()) {
            notice.text = "Notifications are off for this app: dedicated mode runs, but its notification is hidden. Allow notifications in the app's settings to see it."
            notice.visibility = View.VISIBLE
        } else {
            notice.visibility = View.GONE
        }
        val up = UpdateCheck.available(this)
        update.visibility = if (up != null) View.VISIBLE else View.GONE
        download.visibility = update.visibility
        if (up != null) update.text = "Update available: ${up.versionName} (this is ${BuildConfig.VERSION_NAME})."
        val cfg = Satellite.config(this)
        if (cfg == null) {
            status.text = "Not registered. Enter the address of the central server your operator gave you (or scan its QR code), then tap Register."
            networks.text = ""
            return
        }
        worker.execute {
            val js = try {
                JSONObject(Mobile.status(Satellite.host(this), cfg))
            } catch (e: Exception) {
                null
            }
            ui.post { if (js != null && main) render(js) }
        }
    }

    private fun render(s: JSONObject) {
        val sb = StringBuilder()
        when (s.optString("state")) {
            "approved" -> sb.append("Approved: ${s.optString("id")}")
            "pending" -> sb.append("Waiting for approval.\nPairing code: ${s.optString("pairing")}\n(the operator compares it with the pending list)")
            "rejected" -> sb.append("Refused by the operator; asking again later.")
            "closed" -> sb.append("Registration is closed on this server.")
            "registering" -> sb.append("Registering…  pairing code ${s.optString("pairing")}")
            else -> sb.append("Registering…")
        }
        sb.append("\nDevice: ${s.optString("device")}")
        val running = s.optString("running")
        sb.append("\nRunning: ${if (running.isEmpty()) "nothing now" else running}, mode ${Satellite.mode(this)}")
        if (s.optString("error").isNotEmpty()) sb.append("\nError: ${s.optString("error")}")
        status.text = sb

        val n = StringBuilder()
        s.optJSONObject("data")?.let { d ->
            n.append("Data this month (${d.optString("month")}): mobile ${size(d.optLong("cell"))}, " +
                "Wi-Fi ${size(d.optLong("wifi"))}, server ${size(d.optLong("central"))}\n")
        }
        val nets = s.optJSONObject("networks")
        for ((key, label) in listOf("cell" to "Mobile network", "wifi" to "Wi-Fi")) {
            val o = nets?.optJSONObject(key) ?: continue
            n.append("\n== $label")
            val isp = o.optString("isp")
            if (isp.isNotEmpty()) {
                n.append(": $isp")
                if (o.optLong("asn") > 0) n.append(" (AS${o.optLong("asn")}, ${o.optString("isp_type")})")
            }
            if (o.optBoolean("offline")) n.append("  OFFLINE")
            n.append("\n")
            o.optJSONObject("budget")?.let { b ->
                val lim = b.optLong("limit")
                n.append("  metered: ${size(b.optLong("used"))}${if (lim > 0) " of ${size(lim)}" else ""} this month\n")
            }
            if (o.optInt("interval") > 0) n.append("  every ${o.optInt("interval") / 60} min\n")
            if (o.optInt("queued") > 0) n.append("  ${o.optInt("queued")} rounds queued\n")
            val r = o.optJSONObject("round")
            if (r == null) {
                n.append("  no round yet\n")
                continue
            }
            n.append("  last round ${time(r.optString("time"))}: ${r.optInt("checks")} checks, " +
                "${r.optInt("failed")} failed, ${size(r.optLong("bytes"))}, " +
                "${if (r.optBoolean("delivered")) "sent" else "queued"}\n")
            r.optJSONArray("you")?.let { if (it.length() > 0) n.append("  seen as ${it.join(", ").replace("\"", "")}\n") }
            r.optJSONArray("control")?.let { c ->
                for (i in 0 until c.length()) {
                    val x = c.getJSONObject(i)
                    n.append("  control ${x.optString("family")}: ${x.optString("result")}\n")
                }
            }
            o.optJSONArray("targets")?.let { ts ->
                for (i in 0 until ts.length()) {
                    val t = ts.getJSONObject(i)
                    n.append("  ${if (t.optBoolean("ok")) "ok  " else "FAIL"} ${t.optString("server")} ${t.optString("name")}")
                    val f = t.optJSONArray("failed")
                    if (f != null && f.length() > 0) n.append("  ${f.join(" ").replace("\"", "")}")
                    n.append("\n")
                }
            }
        }
        networks.text = n
    }

    private fun size(b: Long): String = when {
        b >= 1_000_000 -> "%.1f MB".format(b / 1e6)
        b >= 1_000 -> "%.1f KB".format(b / 1e3)
        else -> "$b B"
    }

    private fun time(iso: String): String = try {
        SimpleDateFormat("d MMM HH:mm:ss", Locale.getDefault()).format(Date.from(OffsetDateTime.parse(iso).toInstant()))
    } catch (e: Exception) {
        iso
    }

    override fun onDestroy() {
        worker.shutdown()
        super.onDestroy()
    }

    companion object {
        const val REQ_SCAN = 1
        const val REQ_NOTIFICATIONS = 2
    }
}
