package org.onebusaway.vehicletracker.service

import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Typeface
import androidx.core.graphics.applyCanvas
import androidx.core.graphics.createBitmap

/** How much of the badge's width its name may take, and how tall the name is when it has the room. */
private const val BADGE_NAME_WIDTH = 0.84f
private const val BADGE_NAME_HEIGHT = 0.5f
private const val BADGE_CORNER = 0.24f

/** The route's [name] on a rounded square of its [color], as a picture, because a notification can't draw the app's badge. */
internal fun routeBadge(name: String, color: Int, textColor: Int, sizePx: Int): Bitmap =
    createBitmap(sizePx, sizePx).applyCanvas {
        val square = Paint(Paint.ANTI_ALIAS_FLAG).apply { this.color = color }
        drawRoundRect(0f, 0f, sizePx.toFloat(), sizePx.toFloat(), sizePx * BADGE_CORNER, sizePx * BADGE_CORNER, square)
        drawInTheMiddle(name, textColor, height = sizePx * BADGE_NAME_HEIGHT, room = sizePx * BADGE_NAME_WIDTH)
    }

/** The route's [name] in place of the app's icon. Android takes only its shape and colours it itself. */
internal fun routeNameIcon(name: String, sizePx: Int): Bitmap =
    createBitmap(sizePx, sizePx).applyCanvas { drawInTheMiddle(name, Color.WHITE, height = sizePx.toFloat(), room = sizePx.toFloat()) }

/** [name] at a text size of [height], or smaller when it is wider than [room]. */
private fun Canvas.drawInTheMiddle(name: String, color: Int, height: Float, room: Float) {
    val paint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        this.color = color
        typeface = Typeface.DEFAULT_BOLD
        textAlign = Paint.Align.CENTER
        textSize = height
    }
    val nameWidth = paint.measureText(name)
    if (nameWidth > room) paint.textSize *= room / nameWidth
    drawText(name, width / 2f, (this.height - paint.ascent() - paint.descent()) / 2f, paint)
}
