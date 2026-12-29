"""Feishu inline emoji keys and how Persona Messages draws them as text."""

EMOJI = {
    "THUMBSUP": "👍", "OK": "👌", "DONE": "✅", "HEART": "❤️", "SMILE": "😊", "LAUGH": "😄",
    "CLAP": "👏", "PARTY": "🎉", "SALUTE": "🫡", "FISTBUMP": "🤜🤛", "FACEPALM": "🤦", "SOB": "😭",
    "THINKING": "🤔", "GLANCE": "👀", "MUSCLE": "💪", "JIAYI": "➕1", "COFFEE": "☕", "ROSE": "🌹",
    "CAKE": "🎂", "FIRE": "🔥", "HUG": "🤗", "THANKS": "🙏", "WAVE": "👋", "SURPRISED": "😮",
}


def text(key):
    """Display text for an emoji key, or the key in brackets when there is no known Unicode form."""
    return EMOJI.get(key, "[%s]" % key)
